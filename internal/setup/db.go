package setup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// ErrNotSeeded reports a database without a setup.
var ErrNotSeeded = errors.New("setup: the database has no setup yet; run wisp seed")

// Seeded says when and from what the stored setup came.
type Seeded struct {
	At   time.Time `json:"at"`
	From string    `json:"from"`
	// Hash identifies the setup's content.
	Hash string `json:"hash"`
}

// Seed stores d only when the database has no setup yet, and reports
// whether it did.
func Seed(ctx context.Context, db *store.DB, d Data, from string) (bool, error) {
	if _, err := Info(ctx, db); err == nil {
		return false, nil
	} else if !errors.Is(err, ErrNotSeeded) {
		return false, err
	}
	return true, Save(ctx, db, d, from)
}

// Save replaces the stored setup with d. Items are kept.
func Save(ctx context.Context, db *store.DB, d Data, from string) error {
	if err := d.Validate(); err != nil {
		return err
	}
	now := time.Now()
	sections := []struct {
		key   string
		value any
	}{
		{"front", d.Catalog.Settings}, {"brain", d.Brain}, {"mcp", d.MCP}, {"prompt", d.Catalog.Prompt}, {"sources", d.Catalog.Sources},
		{"status", d.Catalog.Status}, {"abilities", d.Catalog.Abilities},
		{"unsayable", d.Catalog.Unsayable}, {"register", d.Catalog.Register},
	}
	whole, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	sum := sha256.Sum256(whole)
	return db.Tx(ctx, "setup.save", func(tx *store.Tx) error {
		for _, q := range []string{`DELETE FROM operators`, `DELETE FROM personas`, `DELETE FROM setup`} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		put := func(q string, args ...any) error {
			_, err := tx.ExecContext(ctx, q, args...)
			return err
		}
		for _, s := range sections {
			b, err := json.Marshal(s.value)
			if err != nil {
				return fmt.Errorf("setup: %s: %w", s.key, err)
			}
			if err := put(`INSERT INTO setup (key, value, updated_at) VALUES (?, ?, ?)`, s.key, string(b), now.UnixMilli()); err != nil {
				return err
			}
		}
		layers := append([]persona.Persona{d.Base}, d.Personas...)
		for i, p := range layers {
			layer := "persona"
			if i == 0 {
				layer = "base"
			}
			b, err := json.Marshal(p)
			if err != nil {
				return err
			}
			if err := put(`INSERT INTO personas (id, layer, doc, updated_at) VALUES (?, ?, ?, ?)`, p.ID, layer, string(b), now.UnixMilli()); err != nil {
				return fmt.Errorf("setup: persona %q: %w", p.ID, err)
			}
		}
		for _, o := range d.Operators {
			b, err := json.Marshal(o)
			if err != nil {
				return err
			}
			if err := put(`INSERT INTO operators (id, persona_id, doc, updated_at) VALUES (?, ?, ?, ?)`, o.ID, o.Persona, string(b), now.UnixMilli()); err != nil {
				return fmt.Errorf("setup: operator %q: %w", o.ID, err)
			}
		}
		b, err := json.Marshal(Seeded{At: now, From: from, Hash: hex.EncodeToString(sum[:])})
		if err != nil {
			return err
		}
		return put(`INSERT INTO setup (key, value, updated_at) VALUES ('seeded', ?, ?)`, string(b), now.UnixMilli())
	})
}

// Info returns where the stored setup came from, or ErrNotSeeded.
func Info(ctx context.Context, db *store.DB) (Seeded, error) {
	var s Seeded
	var v string
	err := db.Read().QueryRowContext(ctx, `SELECT value FROM setup WHERE key = 'seeded'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotSeeded
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal([]byte(v), &s)
}

// Load reads the stored setup.
func Load(ctx context.Context, db *store.DB) (Data, error) {
	var d Data
	if _, err := Info(ctx, db); err != nil {
		return d, err
	}
	c := &d.Catalog
	targets := map[string]any{"front": &c.Settings, "prompt": &c.Prompt, "sources": &c.Sources, "status": &c.Status,
		"abilities": &c.Abilities, "unsayable": &c.Unsayable, "register": &c.Register}
	// A setup stored before the brain and mcp sections existed keeps the
	// built-in ones.
	def := Default()
	d.Brain, d.MCP = def.Brain, def.MCP
	targets["brain"], targets["mcp"] = &d.Brain, &d.MCP
	later := map[string]bool{"brain": true, "mcp": true}
	for key, v := range targets {
		var raw string
		err := db.Read().QueryRowContext(ctx, `SELECT value FROM setup WHERE key = ?`, key).Scan(&raw)
		if later[key] && errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return d, fmt.Errorf("setup: section %s: %w", key, err)
		}
		if err := json.Unmarshal([]byte(raw), v); err != nil {
			return d, fmt.Errorf("setup: section %s: %w", key, err)
		}
	}
	err := rows(ctx, db, `SELECT layer, doc FROM personas ORDER BY layer = 'persona', id`, func(layer, doc string) error {
		var p persona.Persona
		if err := json.Unmarshal([]byte(doc), &p); err != nil {
			return err
		}
		if layer == "base" {
			d.Base = p
		} else {
			d.Personas = append(d.Personas, p)
		}
		return nil
	})
	if err != nil {
		return d, fmt.Errorf("setup: personas: %w", err)
	}
	err = rows(ctx, db, `SELECT id, doc FROM operators ORDER BY id`, func(_, doc string) error {
		var o persona.Operator
		if err := json.Unmarshal([]byte(doc), &o); err != nil {
			return err
		}
		d.Operators = append(d.Operators, o)
		return nil
	})
	if err != nil {
		return d, fmt.Errorf("setup: operators: %w", err)
	}
	return d, d.Validate()
}

func rows(ctx context.Context, db *store.DB, q string, fn func(a, b string) error) error {
	rs, err := db.Read().QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer rs.Close()
	for rs.Next() {
		var a, b string
		if err := rs.Scan(&a, &b); err != nil {
			return err
		}
		if err := fn(a, b); err != nil {
			return err
		}
	}
	return rs.Err()
}

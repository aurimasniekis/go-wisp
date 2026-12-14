package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// secretLookup resolves secrets from the secrets store when a key-encryption
// key is at hand (WISP_KEK_FILE, WISP_KEK, or the dev.kek wisp serve --dev
// left next to the database), else from the environment alone. Values are
// never printed or logged.
func secretLookup(ctx context.Context, conn *store.DB, dbPath string) (assistant.Lookup, error) {
	kek, err := secrets.LoadKEK(devKEK(dbPath))
	if err != nil {
		if os.Getenv(secrets.EnvKEKFile) != "" || os.Getenv(secrets.EnvKEK) != "" {
			return nil, err
		}
		return os.Getenv, nil
	}
	kr, err := secrets.OpenKeyring(ctx, conn, kek)
	clear(kek)
	if err != nil {
		return nil, err
	}
	return lookupFrom(ctx, secrets.New(conn, kr, nil)), nil
}

// devKEK returns the dev.kek wisp serve --dev keeps next to the database,
// or "" when there is none.
func devKEK(dbPath string) string {
	dev := filepath.Join(filepath.Dir(dbPath), "dev.kek")
	if _, err := os.Stat(dev); err != nil { //nolint:gosec // the operator's own --db flag, on their machine
		return ""
	}
	return dev
}

// lookupFrom resolves secrets from st, else from the environment; st may be
// nil.
func lookupFrom(ctx context.Context, st *secrets.Store) assistant.Lookup {
	if st == nil {
		return os.Getenv
	}
	return func(name string) string {
		v, ok, err := st.Value(ctx, name)
		switch {
		case err != nil:
			// A stored value that does not open is not replaced by the
			// environment's: whatever needs it fails, naming it.
			fmt.Fprintf(os.Stderr, "wisp: secret %s does not open: %v\n", name, err)
			return ""
		case ok:
			return v
		}
		return os.Getenv(name)
	}
}

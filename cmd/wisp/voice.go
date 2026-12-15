package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/health"
	"github.com/aurimasniekis/go-x/pubsub"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/audiostore"
	"github.com/aurimasniekis/go-wisp/internal/obs"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// voiceParts are the voice layer as serve runs it.
type voiceParts struct {
	Holder *voice.Holder
	Lines  *voice.Lines
	Audio  *audiostore.Store
}

// newVoice opens the audio store under the data directory and returns a
// holder that builds the voice service from the stored voice settings.
func newVoice(conn *store.DB, dataDir string, lookup assistant.Lookup, o voice.Observer, log *slog.Logger) (voiceParts, error) {
	as, err := audiostore.New(conn, filepath.Join(dataDir, "audio"))
	if err != nil {
		return voiceParts{}, err
	}
	lines := voice.NewLines(conn)
	h := voice.NewHolder(func(ctx context.Context) (*voice.Service, error) {
		d, err := setup.Load(ctx, conn)
		if err != nil {
			return nil, err
		}
		return voice.New(voice.Config{Settings: d.Voice, Lookup: lookup, Audio: as, Lines: lines, Observer: o, Log: log,
			OnChange: func(c voice.Change) {
				log.Warn("voice: "+c.Side+" "+c.To.State, "from", c.From, "provider", c.To.Provider, "err", c.To.Error)
			}}), nil
	})
	return voiceParts{Holder: h, Lines: lines, Audio: as}, nil
}

// keepVoice loads the voice service and rebuilds it after the voice
// settings or a secret change (once the changes settle for a moment).
func keepVoice(ctx context.Context, h *voice.Holder, bus *pubsub.Bus[changefeed.Change], log *slog.Logger) {
	sub := bus.Subscribe(64)
	defer sub.Close()
	reload := func() {
		if err := h.Reload(ctx); err != nil {
			log.Warn("voice: load", "err", err)
			return
		}
		st := h.Get().Status()
		log.Info("voice", "tts", st.TTS.State, "stt", st.STT.State)
	}
	reload()
	var settle <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-sub.C():
			if c.Type == "secret" || c.Type == setup.KindSettings && c.ID == setup.SettingsVoice {
				settle = time.After(time.Second)
			}
		case <-settle:
			settle = nil
			reload()
		}
	}
}

// healthChecks are what serve depends on (docs/console.md, "Health and
// metrics").
func healthChecks(conn *store.DB, dataDir string, h *voice.Holder) []health.Check {
	side := func(name string, get func(voice.Status) voice.Side) health.Check {
		return health.Check{Name: name, Func: func(context.Context) error {
			s := h.Get()
			if s == nil {
				return health.Degrade("not_loaded", errors.New("the voice settings are not loaded"))
			}
			st := get(s.Status())
			switch st.State {
			case voice.StateOK, voice.StateOff:
				return nil
			case voice.StateDegraded:
				return health.Degrade("fallback", fmt.Errorf("on the fallback provider %s", st.Provider))
			case voice.StateUnavailable:
				return health.Degrade("unavailable", errors.New(st.Error))
			default:
				return health.Fail("down", fmt.Errorf("%s: %s", st.Provider, st.Error))
			}
		}}
	}
	return []health.Check{
		{Name: "db", Required: true, Func: func(ctx context.Context) error { return conn.Read().PingContext(ctx) }},
		health.DirWritable("data.writable", dataDir),
		// A flat 10 GB, not a share of the disk: on a big, busy home disk 5% is
		// tens of GB and warns all the time.
		health.DiskSpace("data.disk", dataDir, 10_000_000_000, 0),
		side("voice.tts", func(s voice.Status) voice.Side { return s.TTS }),
		side("voice.stt", func(s voice.Status) voice.Side { return s.STT }),
	}
}

// newObs returns the health checker (its checks are added once what they
// check exists) and the metrics.
func newObs(dataDir string, log *slog.Logger) (*obs.Health, *obs.Metrics, error) {
	hl := obs.NewHealth(health.WithLogger(log))
	m, err := obs.NewMetrics(version, "", hl)
	if err != nil {
		return nil, nil, err
	}
	if err := m.RegisterFilesystems(map[string]string{"data": dataDir}); err != nil {
		return nil, nil, err
	}
	return hl, m, nil
}

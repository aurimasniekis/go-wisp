package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/health"
	"github.com/aurimasniekis/go-x/pubsub"

	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// ssoFrom loads the stored SSO providers and sign_in settings.
func ssoFrom(conn *store.DB) func(ctx context.Context) (signin.SSO, error) {
	return func(ctx context.Context) (signin.SSO, error) {
		d, err := setup.FromResources(ctx, conn.Read())
		return signin.SSO{Providers: d.SSOProviders, Settings: d.SignIn}, err
	}
}

// keepSignIn rebuilds the sign-in API after the SSO providers, the sign_in
// settings or a secret change (once the changes settle for a moment).
func keepSignIn(ctx context.Context, s *signin.Service, bus *pubsub.Bus[changefeed.Change], log *slog.Logger) {
	sub := bus.Subscribe(64)
	defer sub.Close()
	var settle <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-sub.C():
			if c.Type == "secret" || c.Type == setup.KindSSOProvider || c.Type == setup.KindSettings && c.ID == setup.SettingsSignIn {
				settle = time.After(time.Second)
			}
		case <-settle:
			settle = nil
			if err := s.Reload(ctx); err != nil {
				log.Warn("signin: reload", "err", err)
			}
		}
	}
}

// ssoCheck reports a stored SSO configuration that is not in use.
func ssoCheck(s *signin.Service) health.Check {
	return health.Check{Name: "signin.sso", Func: func(context.Context) error {
		if p := s.SSOProblem(); p != "" {
			return health.Degrade("sso_off", errors.New(p))
		}
		return nil
	}}
}

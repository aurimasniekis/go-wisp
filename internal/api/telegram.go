package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/telegram"
)

var errNoTelegram = apperr.New(apperr.CodeUnavailable, "the Telegram gateway is not running on this server")

func registerTelegram(a huma.API, d *Deps) {
	tag := "Telegram"
	svc := func() (*telegram.Service, error) {
		if d.Telegram == nil {
			return nil, fail(errNoTelegram)
		}
		return d.Telegram, nil
	}
	// Logging the account in or out changes who she is on Telegram: a
	// recent sign-in is asked for.
	sensitive := func(o huma.Operation) huma.Operation {
		o.Middlewares = huma.Middlewares{d.stepUp(false)}
		return o
	}
	step := func(err error) error {
		switch {
		case err == nil:
			return nil
		case errors.Is(err, telegram.ErrLoginState), errors.Is(err, telegram.ErrNotStarted):
			return apperr.New(apperr.CodeConflict, "%s", err.Error())
		}
		return apperr.New(apperr.CodeInvalid, "%s", err.Error())
	}
	huma.Register(a, op("get-telegram", http.MethodGet, "/telegram",
		"The Telegram gateway: the account's login state, the libraries, and the operators found", tag),
		func(context.Context, *struct{}) (*body[telegram.Status], error) {
			s, err := svc()
			if err != nil {
				return nil, err
			}
			return &body[telegram.Status]{s.Status()}, nil
		})
	type phoneIn struct {
		Body struct {
			Phone string `json:"phone" minLength:"5" maxLength:"20" doc:"The account's phone number, with the country code"`
		}
	}
	huma.Register(a, sensitive(op("telegram-login", http.MethodPost, "/telegram/login",
		"Start logging the account in: Telegram sends a code to its other sessions or by SMS", tag)),
		func(ctx context.Context, in *phoneIn) (*body[telegram.Status], error) {
			s, err := svc()
			if err != nil {
				return nil, err
			}
			if err := s.Phone(ctx, in.Body.Phone); err != nil {
				return nil, step(err)
			}
			return &body[telegram.Status]{s.Status()}, nil
		})
	type codeIn struct {
		Body struct {
			Code string `json:"code" minLength:"3" maxLength:"16" doc:"The code Telegram sent"`
		}
	}
	huma.Register(a, sensitive(op("telegram-code", http.MethodPost, "/telegram/code", "Answer the login with the code Telegram sent", tag)),
		func(ctx context.Context, in *codeIn) (*body[telegram.Status], error) {
			s, err := svc()
			if err != nil {
				return nil, err
			}
			if err := s.Code(ctx, in.Body.Code); err != nil {
				return nil, step(err)
			}
			return &body[telegram.Status]{s.Status()}, nil
		})
	type passwordIn struct {
		Body struct {
			Password string `json:"password" minLength:"1" maxLength:"256" doc:"The account's two-step verification password; never stored"`
		}
	}
	huma.Register(a, sensitive(op("telegram-password", http.MethodPost, "/telegram/password",
		"Answer the login with the two-step verification password", tag)),
		func(ctx context.Context, in *passwordIn) (*body[telegram.Status], error) {
			s, err := svc()
			if err != nil {
				return nil, err
			}
			if err := s.Password(ctx, in.Body.Password); err != nil {
				return nil, step(err)
			}
			return &body[telegram.Status]{s.Status()}, nil
		})
	huma.Register(a, sensitive(op("telegram-logout", http.MethodPost, "/telegram/logout",
		"Log the account out: its Telegram session ends, and a new login starts", tag)),
		func(ctx context.Context, _ *struct{}) (*body[telegram.Status], error) {
			s, err := svc()
			if err != nil {
				return nil, err
			}
			if err := s.Logout(ctx); err != nil {
				return nil, step(err)
			}
			return &body[telegram.Status]{s.Status()}, nil
		})
}

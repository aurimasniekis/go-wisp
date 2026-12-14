package signin

import (
	"errors"
	"fmt"
	"hash/fnv"
	"net/url"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/netpolicy"

	"github.com/aurimasniekis/go-wisp/internal/secrets"
)

// SSOProvider is an sso_provider resource: one OpenID Connect provider
// (docs/console.md, "Accounts and sign-in").
type SSOProvider struct {
	// ID names it in URLs: the callback is
	// <public-url>/api/v1/auth/sso/<id>/callback.
	ID    string `json:"id" yaml:"id" pattern:"^[a-z0-9][a-z0-9_-]{0,31}$" doc:"The provider's id, used in its callback URL"`
	Label string `json:"label,omitempty" yaml:"label" doc:"The sign-in button's text; default the id"`
	// Issuer is the provider's issuer URL, as in its tokens' iss claim.
	Issuer   string `json:"issuer" yaml:"issuer" doc:"The issuer URL (https), as in the tokens' iss claim"`
	ClientID string `json:"client_id" yaml:"client_id"`
	// ClientSecret is a ${NAME} secret reference; empty for a public client.
	ClientSecret string   `json:"client_secret,omitempty" yaml:"client_secret" doc:"A ${NAME} secret reference; empty for a public client"`
	Scopes       []string `json:"scopes,omitempty" yaml:"scopes" doc:"Scopes besides openid; default email and profile"`
	GroupsClaim  string   `json:"groups_claim,omitempty" yaml:"groups_claim" doc:"The claim with the user's groups (default groups); dots for nested claims"`
}

// Settings are the sign_in settings.
type Settings struct {
	// JIT creates an account at a first SSO sign-in that passes its rules;
	// nil: SSO signs in only identities already linked to an account.
	JIT *JIT `json:"jit,omitempty" yaml:"jit"`
	// SSOSecondFactor makes an SSO sign-in of an account with an
	// authenticator app still ask for its code.
	SSOSecondFactor bool `json:"sso_second_factor,omitempty" yaml:"sso_second_factor"`
}

// JIT are the rules a first SSO sign-in must pass to create an account.
// Every rule set must pass; an empty one allows any.
type JIT struct {
	EmailDomains         []string `json:"email_domains,omitempty" yaml:"email_domains" doc:"Allowed e-mail domains (a verified e-mail is then required)"`
	Groups               []string `json:"groups,omitempty" yaml:"groups" doc:"The user must be in one of these groups"`
	Tenants              []string `json:"tenants,omitempty" yaml:"tenants" doc:"Allowed Microsoft Entra tenant ids"`
	HostedDomains        []string `json:"hosted_domains,omitempty" yaml:"hosted_domains" doc:"Allowed Google Workspace domains"`
	RequireVerifiedEmail bool     `json:"require_verified_email,omitempty" yaml:"require_verified_email"`
}

var providerID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// MaxSSOProviders is how many providers work at once: go-x auth/webapi
// v0.1.0 sends every flow the same redirect URI (a go-x task asks for one
// per provider).
const MaxSSOProviders = 1

// Validate checks a provider.
func (p SSOProvider) Validate() error {
	var errs []error
	if !providerID.MatchString(p.ID) {
		errs = append(errs, fmt.Errorf("id %q: lower-case letters, digits, - and _, up to 32", p.ID))
	}
	if !issuerOK(p.Issuer) {
		errs = append(errs, fmt.Errorf("issuer %q: an https URL without query or fragment", p.Issuer))
	}
	if p.ClientID == "" {
		errs = append(errs, errors.New("client_id is empty"))
	}
	if p.ClientSecret != "" && !secretRef.MatchString(p.ClientSecret) {
		errs = append(errs, errors.New("client_secret must be a ${NAME} secret reference"))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("sso_provider %s: %w", p.ID, err)
	}
	return nil
}

var secretRef = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*\}$`)

// issuerOK accepts an https URL without query or fragment, or http on a
// loopback host (a provider on this machine).
func issuerOK(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && loopbackHost(u.Hostname())
}

func loopbackHost(h string) bool { return h == "localhost" || h == "127.0.0.1" || h == "::1" }

// ValidateSSO checks the providers and the settings together.
func ValidateSSO(ps []SSOProvider, _ Settings) error {
	var errs []error
	seen := map[string]bool{}
	for _, p := range ps {
		if err := p.Validate(); err != nil {
			errs = append(errs, err)
		}
		if seen[p.ID] {
			errs = append(errs, fmt.Errorf("sso_provider %s is listed twice", p.ID))
		}
		seen[p.ID] = true
	}
	if len(ps) > MaxSSOProviders {
		errs = append(errs, fmt.Errorf("sso_provider: %d providers, but only %d works for now (go-x auth/webapi sends every provider the same redirect URI)",
			len(ps), MaxSSOProviders))
	}
	return errors.Join(errs...)
}

// SSO is what the sign-in service needs of the stored SSO configuration.
type SSO struct {
	Providers []SSOProvider
	Settings  Settings
}

// ssoOptions builds the webapi options for the SSO configuration; lookup
// gives a secret's value.
func (s *Service) ssoOptions(sso SSO, lookup func(string) string) ([]webapi.Option, error) {
	opts := []webapi.Option{webapi.WithSSOSecondFactor(sso.Settings.SSOSecondFactor)}
	if j := sso.Settings.JIT; j != nil {
		opts = append(opts, webapi.WithJIT(oidc.JITRules{EmailDomains: j.EmailDomains, Groups: j.Groups, Tenants: j.Tenants,
			HostedDomains: j.HostedDomains, RequireVerifiedEmail: j.RequireVerifiedEmail}))
	}
	if len(sso.Providers) == 0 {
		return opts, nil
	}
	if err := ValidateSSO(sso.Providers, sso.Settings); err != nil {
		return nil, err
	}
	var providers []webapi.SSOProvider
	for _, p := range sso.Providers {
		secret := ""
		if p.ClientSecret != "" {
			name := strings.TrimSuffix(strings.TrimPrefix(p.ClientSecret, "${"), "}")
			if secret = lookup(name); secret == "" {
				return nil, fmt.Errorf("sso_provider %s: the secret %s is not set", p.ID, name)
			}
		}
		u, _ := url.Parse(p.Issuer)
		providers = append(providers, webapi.SSOProvider{Label: p.Label, Provider: oidc.Provider{ID: p.ID, Issuer: p.Issuer,
			ClientID: p.ClientID, ClientSecret: secret, Scopes: p.Scopes, GroupsClaim: p.GroupsClaim,
			AllowPrivateNetwork: loopbackHost(u.Hostname()), Version: version(p, secret)}})
	}
	redirect := strings.TrimRight(s.cfg.PublicURL, "/") + s.cfg.Prefix + "/sso/" + sso.Providers[0].ID + "/callback"
	client := oidc.NewClient(sqlstore.OIDCStates(s.cfg.DB.DB), append([]oidc.Option{oidc.WithRedirectURI(redirect),
		oidc.WithSealer(s.cfg.Keyring.Sealer(secrets.PurposeAuth)), oidc.WithClock(s.cfg.Now), oidc.WithLogger(s.cfg.Log),
		// https only, but for a provider on this machine.
		oidc.WithNetPolicy(netpolicy.Policy{AllowHTTP: loopbackHost})},
		s.oidcOpts...)...)
	return append(opts, webapi.WithOIDC(client, providers...)), nil
}

// version changes with the provider's configuration, so the client drops
// what it cached about the old one.
func version(p SSOProvider, secret string) int64 {
	h := fnv.New64a()
	for _, s := range append([]string{p.Issuer, p.ClientID, secret, p.GroupsClaim}, p.Scopes...) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	return int64(h.Sum64() >> 1)
}

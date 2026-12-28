package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

const accountUsage = `wisp account: console accounts (docs/console.md, "Accounts and sign-in").

Usage:
  wisp account add <username> [--name "…"] [--password-stdin] [--sso-only]
  wisp account list
  wisp account passwd <username> [--password-stdin] [--revoke-tokens]
                                                       set a password; the account's sessions end
  wisp account reset-2fa <username>                   turn the second factor off; sessions end
  wisp account delete <username>                      its sessions end, its API tokens are revoked
  wisp account token <username> --name <name> [--ttl 720h]
                                                       issue an API token (printed once)

passwd leaves the account's API tokens working, which is right for a forgotten
password. Add --revoke-tokens if someone else may have had access: the iOS app
then needs a new token.

Flags: --db (as wisp serve). The key-encryption key comes from WISP_KEK_FILE,
WISP_KEK or the dev.kek wisp serve --dev keeps next to the database.
`

// accountCmd manages console accounts from the command line: how the first
// one is made.
func accountCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, err := fmt.Fprint(out, accountUsage)
		return err
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("account "+sub, flag.ContinueOnError)
	fs.SetOutput(out)
	dbPath := dbFlag(fs)
	name := fs.String("name", "", "display name (add), or the token's name (token)")
	stdin := fs.Bool("password-stdin", false, "read the password from the first line of stdin instead of prompting")
	ssoOnly := fs.Bool("sso-only", false, "add: no password; the account signs in through SSO only")
	revoke := fs.Bool("revoke-tokens", false, "passwd: also revoke the account's API tokens")
	ttl := fs.Duration("ttl", 0, "token: how long it lasts (default 30 days)")
	// Flags may come after the username.
	var pos []string
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return err
		}
		rest = fs.Args()
		if len(rest) > 0 {
			pos, rest = append(pos, rest[0]), rest[1:]
		}
	}
	needUser := sub != "list"
	if needUser && len(pos) != 1 || !needUser && len(pos) != 0 {
		return fmt.Errorf("wisp account %s: wrong arguments\n\n%s", sub, accountUsage)
	}
	conn, err := openDB(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	s, err := openSignIn(ctx, conn, *dbPath)
	if err != nil {
		return err
	}
	switch sub {
	case "list":
		as, err := s.Accounts.List(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "USERNAME\tNAME\tROLE\tPASSWORD\t2FA\tSSO\tCREATED")
		for _, a := range as {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%s\n", a.Username, a.DisplayName, a.Role, yes(a.HasPassword), yes(a.TwoFactor), a.Identities, a.CreatedAt.Format(time.DateOnly))
		}
		return tw.Flush()
	case "add":
		h := ""
		if !*ssoOnly {
			pw, err := readPassword(in, out, *stdin)
			if err != nil {
				return err
			}
			if h, err = hashPassword(ctx, s, pw); err != nil {
				return err
			}
		}
		a, err := s.Accounts.Create(ctx, pos[0], *name, h)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "added %s (%s)\n", a.Username, a.Role)
		return err
	}
	a, err := s.Accounts.Get(ctx, pos[0])
	if err != nil {
		return err
	}
	switch sub {
	case "passwd":
		pw, err := readPassword(in, out, *stdin)
		if err != nil {
			return err
		}
		h, err := hashPassword(ctx, s, pw)
		if err != nil {
			return err
		}
		revoked, err := s.SetPassword(ctx, a.ID, h, "", *revoke)
		if err != nil {
			return err
		}
		rest := "its API tokens still work"
		if *revoke {
			rest = fmt.Sprintf("its API tokens were revoked (%d)", revoked)
		}
		_, err = fmt.Fprintf(out, "set the password of %s; its sessions ended, %s\n", a.Username, rest)
		return err
	case "reset-2fa":
		if err := s.ResetSecondFactor(ctx, a.ID, ""); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "turned the second factor of %s off; its sessions ended\n", a.Username)
		return err
	case "delete":
		if err := s.DeleteAccount(ctx, a.ID); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "deleted %s\n", a.Username)
		return err
	case "token":
		if strings.TrimSpace(*name) == "" {
			return errors.New("wisp account token: give the token a --name")
		}
		raw, err := s.IssueToken(ctx, a.ID, *name, nil, *ttl)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, raw)
		return err
	}
	return fmt.Errorf("unknown command %q\n\n%s", sub, accountUsage)
}

func yes(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// openSignIn builds the sign-in service over conn with the keyring.
func openSignIn(ctx context.Context, conn *store.DB, dbPath string) (*signin.Service, error) {
	kek, err := secrets.LoadKEK(devKEK(dbPath))
	if err != nil {
		return nil, err
	}
	kr, err := secrets.OpenKeyring(ctx, conn, kek)
	clear(kek)
	if err != nil {
		return nil, err
	}
	return signin.New(ctx, signin.Config{DB: conn, Keyring: kr, PublicURL: "http://127.0.0.1", Prefix: api.Prefix + "/auth"})
}

func hashPassword(ctx context.Context, s *signin.Service, pw string) (string, error) {
	if len(pw) < api.MinPassword {
		return "", fmt.Errorf("a password needs at least %d characters", api.MinPassword)
	}
	return s.Hasher.Hash(ctx, pw)
}

// readPassword reads a password: from stdin's first line, or asked twice on
// the terminal without echo.
func readPassword(in io.Reader, out io.Writer, stdin bool) (string, error) {
	f, isFile := in.(*os.File)
	if stdin || !isFile || !term.IsTerminal(int(f.Fd())) {
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(out, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(out)
		return string(b), err
	}
	pw, err := ask("Password: ")
	if err != nil {
		return "", err
	}
	again, err := ask("Again: ")
	if err != nil {
		return "", err
	}
	if pw != again {
		return "", errors.New("the passwords differ")
	}
	return pw, nil
}

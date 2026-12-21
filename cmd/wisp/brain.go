package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// secretLookup resolves secrets from the secrets store when a
// key-encryption key is at hand (WISP_KEK_FILE, WISP_KEK, or the dev.kek
// wisp serve --dev left next to the database), else from the secrets folder
// and the environment, saying so on warn. The check is nil without the store.
// Values are never printed or logged.
func secretLookup(ctx context.Context, conn *store.DB, dbPath string, warn io.Writer) (assistant.Lookup, assistant.SecretCheck, error) {
	files := secretFiles(os.Getenv(EnvSecretsDir), dbPath)
	kek, err := secrets.LoadKEK(devKEK(dbPath))
	if err != nil {
		if secrets.HasKEKEnv() {
			return nil, nil, err
		}
		fmt.Fprintf(warn, "warning: stored secrets are not read, only the secrets folder and the environment: %v\n", err)
		return lookupFrom(ctx, nil, files), nil, nil
	}
	files = files.WithKEK(kek)
	kr, err := secrets.OpenKeyring(ctx, conn, kek)
	clear(kek)
	if err != nil {
		return nil, nil, err
	}
	st := secrets.New(conn, kr, nil)
	return lookupFrom(ctx, st, files), secretCheck(ctx, st), nil
}

// secretCheck reports the stored secrets that do not open.
func secretCheck(ctx context.Context, st *secrets.Store) assistant.SecretCheck {
	return func(name string) error {
		_, _, err := st.Value(ctx, name)
		return err
	}
}

// secretFiles are the secrets folder dir's files, without the key-encryption
// key of the database at dbPath. They warn once, on standard error, when a
// key file can't be read.
func secretFiles(dir, dbPath string) secrets.Files {
	var once sync.Once
	return secrets.Files{Dir: dir, DevKEK: filepath.Join(filepath.Dir(dbPath), "dev.kek"),
		Unreadable: func(err error) {
			once.Do(func() {
				fmt.Fprintf(os.Stderr, "wisp: warning: the key-encryption key file can't be read, so secrets that read as a key are refused: %v\n", err)
			})
		}}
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

// EnvSecretsDir names the folder of secret files (secrets.Files).
const EnvSecretsDir = "WISP_SECRETS_DIR" //nolint:gosec // the name of a folder, not a credential

// lookupFrom resolves ${NAME} references: the stored secret, else the file
// NAME in the secrets folder, else the environment variable NAME. st may be
// nil. The folder and the environment never give wisp's key-encryption key,
// by its variables' names or by its value (secrets.Files.IsKEK).
func lookupFrom(ctx context.Context, st *secrets.Store, files secrets.Files) assistant.Lookup {
	return func(name string) string {
		if st != nil {
			v, ok, err := st.Value(ctx, name)
			switch {
			case err != nil:
				// A stored value that does not open, or is not read, is not
				// replaced by another: whatever needs it fails, naming it.
				what := "does not open"
				if errors.Is(err, secrets.ErrRead) {
					what = "could not be read"
				}
				fmt.Fprintf(os.Stderr, "wisp: secret %s %s: %v\n", name, what, err)
				return ""
			case ok:
				return v
			}
		}
		if secrets.Hidden(name) {
			return ""
		}
		if v, ok := files.Value(name); ok {
			return v
		}
		if v := os.Getenv(name); !files.IsKEK(v) {
			return v
		}
		return ""
	}
}

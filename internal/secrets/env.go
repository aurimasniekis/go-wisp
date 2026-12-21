package secrets

import (
	"os"
	"sync"
)

// held keeps the key-encryption key's variables while HoldKEKEnv has taken
// them out of the environment.
var held = struct {
	sync.Mutex
	vars map[string]string
}{vars: map[string]string{}}

// HoldKEKEnv moves WISP_KEK_FILE and WISP_KEK out of the process environment
// into memory, so that no process started from then on inherits them: every
// way of starting one builds on that environment. LoadKEK and Files still
// read them. release puts back what this call took. wisp holds them for the
// whole of a command, before it starts anything.
//
// It does not change what the kernel shows as the process's initial
// environment (Linux's /proc/<pid>/environ).
func HoldKEKEnv() (release func()) {
	held.Lock()
	defer held.Unlock()
	var took []string
	for _, name := range []string{EnvKEKFile, EnvKEK} {
		if v, ok := os.LookupEnv(name); ok {
			held.vars[name] = v
			_ = os.Unsetenv(name) // fails on Windows only, for a malformed name
			took = append(took, name)
		}
	}
	return func() {
		held.Lock()
		defer held.Unlock()
		for _, name := range took {
			_ = os.Setenv(name, held.vars[name]) // as it was
			delete(held.vars, name)
		}
	}
}

// HasKEKEnv reports whether WISP_KEK_FILE or WISP_KEK names a key.
func HasKEKEnv() bool { return kekEnv(EnvKEKFile) != "" || kekEnv(EnvKEK) != "" }

// kekEnv is the value of one of the key's variables: the environment's, else
// the one HoldKEKEnv holds.
func kekEnv(name string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	held.Lock()
	defer held.Unlock()
	return held.vars[name]
}

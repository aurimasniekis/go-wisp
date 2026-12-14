# cmd/wisp

The single Go binary, `wisp`. Subcommands such as `serve` (the server), `node` (a node agent host) and `ctl` (operator commands) will live here as thin entry points over the Go packages. For now `main.go` only prints the version that the build injects and exits.

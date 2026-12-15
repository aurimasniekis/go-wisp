# cmd/wisp

The single Go binary, `wisp`, as thin entry points over the Go packages:

| Command | What it does |
|---|---|
| `wisp version` | Prints the version that the build injects. |
| `wisp seed` | Stores a setup file in an empty database; does nothing if the database has a setup. |
| `wisp import` | Replaces the stored setup with a setup file. Items are kept. |
| `wisp config` | Lists, prints, creates, replaces or deletes one setup resource (`put` reads JSON from stdin or `-f`). |
| `wisp chat` | Talks to the Front from the terminal, as the operator, on one source at a time. |
| `wisp items` | Prints the stored items as JSON lines. |

Every command takes `--db` (default `$WISP_DB`, else `data/wisp.db`). `serve`, `node` and `ctl` come later.

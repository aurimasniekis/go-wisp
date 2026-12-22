# ui

The console's web UI (docs/console.md, "Web UI"). It is built with React 19, Vite 8 and TypeScript, TanStack Router
(file routes), Query, Form and Table, and Mantine 9 themed from go-orbit's design tokens. It follows go-spaceman's web
UI in layout and code.

Node 26 (`.node-version`) and pnpm (`packageManager` in `package.json`) are pinned. Corepack provides that pnpm, and
Node no longer ships it: run `npm install -g corepack && corepack enable` with the npm of a Node you can write to
(nvm or fnm); a system-wide install needs `sudo`.

## Develop

```sh
pnpm install
pnpm dev        # http://localhost:5173, /api proxied to a running `wisp serve`
```

The dev server proxies `/api` to `WISP_DEV_API_URL` (default `http://127.0.0.1:8080`).

| Command | What it does |
|---|---|
| `pnpm typecheck` | `tsc --noEmit` |
| `pnpm lint` | ESLint (typescript-eslint, react-hooks, jsx-a11y) |
| `pnpm test` | Vitest with Testing Library in jsdom |
| `pnpm build` | Typecheck, build into `dist/`, then `scripts/check-dist.mjs` (no devtools, inline scripts or cross-origin scripts) |
| `pnpm gen:api` | Generate `src/api/schema.gen.ts` from `../api/openapi.json` |

`make ui-check` runs the same checks as CI (`.github/workflows/ui.yml`). `make ui` builds `dist/`, and
`go build -tags embedui` embeds it (`embed_ui.go`). Without the tag, `ui.Dist()` reports that no UI is built in.

## Layout

| Path | What it holds |
|---|---|
| `src/routes/` | One file per page (TanStack Router file routes; `routeTree.gen.ts` is generated and committed) |
| `src/components/` | The shell (`AppLayout`), `PageHeader` with hub tabs, `DataTable`, `ErrorAlert` and `ProblemAlert`, `Placeholder`, form fields (`form/appForm.tsx`), and the pages' parts: `ResourcePage` and `DocEditor` (configuration as JSON), `PromptDiff`, `conversation/` (the timeline), `feedback/` and `playground/` |
| `src/lib/nav.ts` | The sidebar: plain entries, and hubs (Configuration, Access) whose pages show as tabs |
| `src/lib/` | Logic the pages share, each with tests: `watch.ts` (the change feed), `timeline.ts` and `items.ts` (a conversation's items), `diff.ts`, `problem.ts`, `kinds.ts` (the configuration kinds), `feedback.ts`, `playground.ts` |
| `src/api/` | The openapi-fetch client: credentials, `X-CSRF-Token` on unsafe requests, problem+json errors; `keys.ts` (query keys) and `queries.ts` (the hooks) |
| `src/pages/` | Page tests (outside `routes/`, which holds only routes) |
| `src/test/` | Test setup, and `render.tsx`: the app at a path, a fetch stub per endpoint and a fake EventSource |
| `src/theme/` | The Mantine theme: dark by default with a light scheme, and a contrast test |

## How pages talk to the API

- **Types** come from `src/api/schema.gen.ts`; nothing is typed by hand except the change feed's event (SSE is not in
  the OpenAPI document).
- **Writes** send `If-Match` with the revision the page read. A 412 shows "Changed by someone else" with a reload; a
  422 lists each finding of the whole-setup check, one per line of the problem's `detail`.
- **Live updates:** the shell opens one `EventSource` on `/api/v1/watch?live=1` and invalidates query keys by the
  change's `type` (`lib/watch.ts`); a `gap` or a reconnect invalidates everything. The header's badge shows the
  stream's state. The playground follows its own stream, `/api/v1/playground/{operator}/events`.
- **Counts** (overview, the feedback badge) are list lengths of one page of up to 200: the API has no count
  endpoint, so a full page reads as "200+".

The build inlines no assets (`assetsInlineLimit: 0`), so the page works under a strict CSP.

# ui

The console's web UI (docs/console.md, "Web UI"). It is built with React 19, Vite 8 and TypeScript, TanStack Router
(file routes), Query, Form and Table, and Mantine 8 themed from go-orbit's design tokens. It follows go-spaceman's web
UI in layout and code.

Node 24 (`.node-version`) and pnpm (`packageManager` in `package.json`) are pinned; `corepack enable` provides that pnpm.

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
| `pnpm gen:api` | Generate `src/api/schema.gen.ts` from `../api/openapi.json` (once the API publishes it) |

`make ui-check` runs the same checks as CI (`.github/workflows/ui.yml`). `make ui` builds `dist/`, and
`go build -tags embedui` embeds it (`embed_ui.go`). Without the tag, `ui.Dist()` reports that no UI is built in.

## Layout

| Path | What it holds |
|---|---|
| `src/routes/` | One file per page (TanStack Router file routes; `routeTree.gen.ts` is generated and committed) |
| `src/components/` | The shell (`AppLayout`), `PageHeader` with hub tabs, `DataTable`, `ErrorAlert`, `Placeholder` and form fields (`form/appForm.tsx`) |
| `src/lib/nav.ts` | The sidebar: plain entries, and hubs (Configuration, Access) whose pages show as tabs |
| `src/api/` | The openapi-fetch client: credentials, `X-CSRF-Token` on unsafe requests, problem+json errors |
| `src/theme/` | The Mantine theme: dark by default with a light scheme, and a contrast test |

The build inlines no assets (`assetsInlineLimit: 0`), so the page works under a strict CSP.

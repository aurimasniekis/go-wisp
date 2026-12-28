# The console: API, web UI and Terraform

Status: design, 2026-12-14. Nothing here is built yet; [Order of work](#order-of-work) says what comes first.

The console is how people run Wisp:

- They configure it: operators, personas, the Front, the brain, MCP servers, prompts and secrets.
- They watch what it does: conversations, brain sessions and every item.
- They review it and leave feedback.
- They try it out in the playground.

The same configuration is managed from the web UI, the HTTP API and Terraform (through Terralink). A setup YAML
file still seeds an empty database, but after that the database is the only source of truth, the way go-spaceman
keeps prompts.

## Server

`wisp serve` runs everything in one process:

- the API, under `/api/v1`;
- the web UI, embedded in the binary;
- the Terralink endpoints;
- one hub (Front and brain) per operator.

`wisp chat` stays, as a terminal client.

| Part | Built with |
|---|---|
| Listeners and graceful shutdown | go-x `httpserver` (a `Group`: public listener, optional management listener) |
| Middleware | go-x `httpmw`: request ids, client address behind trusted proxies, security headers with a CSP nonce, no-store on `/api/`, access log, panic recovery, body limits |
| API | huma v2 on `net/http` (`humago`, as go-spaceman), with go-x `humakit` for RFC 9457 problem+json errors, `If-Match` preconditions, cursor pages (`{items, next_cursor}`) and `Idempotency-Key` on creates |
| Errors | go-x `apperr` codes everywhere: API, CLI and Terralink map them the same way |
| Live updates | go-x `changefeed`: every write records a change in its transaction, `GET /api/v1/watch` streams them over SSE, the UI re-reads what changed |
| Audit | go-x `audit` into a go-x `auditchain` hash chain, see [Audit](#audit) |
| UI | go-x `spa`: embedded build, client-side routes, immutable assets, CSP nonce |

The OpenAPI document is generated from the code (`api/openapi.json`, checked by `gen-check`). The UI's types come
from it through openapi-typescript, and the UI calls the API with openapi-fetch.

## Accounts and sign-in

Sign-in is go-x `auth/webapi` (JSON endpoints for the single-page app) over go-x `auth/sqlstore` (SQLite stores),
mounted at `/api/v1/auth`:

- **Password:** Argon2id, through `auth/password`.
- **Second factor:** TOTP with recovery codes, through `auth/otp`. TOTP secrets are sealed with the keyring
  (purpose `totp`); recovery codes are stored as keyed digests, keyed by a random recovery key kept sealed in
  `meta` (purpose `auth`), so a key rotation doesn't invalidate them.
- **SSO:** OpenID Connect providers through `auth/oidc`, with PKCE. An identity is matched on issuer and subject,
  never by e-mail. A first SSO sign-in creates an account only when the sign-in settings' JIT rules allow it
  (e-mail domains, groups, Microsoft tenants, Google Workspace domains); with no rules, SSO works only for
  identities already linked to an account. A signed-in user links an identity from each provider to their own
  account on the account page (`POST /api/v1/auth/sso/<id>/link`, a step-up; the provider asks them to sign in
  again), and unlinks one there; an identity held by another account is refused (`sso_error=linked_elsewhere`),
  and the last way to sign in can't be unlinked. Administrators can unlink identities on the Accounts page.
- **Browser sessions:** `auth/session`, with an HttpOnly cookie (`__Host-wisp_session` over https), a CSRF token
  in `X-CSRF-Token`, same-origin checks, and step-up (`POST /auth/reauth`) for sensitive actions: changing a
  password or the second factor, issuing a token, and managing accounts.
- **API tokens:** `auth/token`, as `wisp_at_…` bearer tokens that each account issues for itself. A token's rights
  are its scope capped by its owner's (`rbac.Cap`). Terraform (Terralink) uses one.
- **Throttling:** `ratelimit` backoff on passwords and codes, per account and per network, kept in the database.

Every request to `/api/v1` needs a session or a token, `--dev` included: `--dev` only means loopback, a dev
key-encryption key and the loopback alias of the public URL. The first account is made on the command line:

```
wisp account add <username> [--name "…"] [--password-stdin]
wisp account list | passwd <username> [--revoke-tokens] | reset-2fa <username> | delete <username>
```

(`make account USERNAME=…` runs the first against the dev database.)

**In the console:**

- **Sign out** ends the session. When that fails, the page says so and the browser stays signed in; the audit log has a
  failed `logout`. When another account has signed in in the same browser meanwhile, its session is left alone and the
  page goes to sign-in.
- Pages need a session. Without one (or with the second factor still to enter) the browser goes to `/sign-in`
  and comes back to where it was (`return_to`, same-origin paths only).
- A session that ends while the page has text that is not saved or sent (a prompt, a configuration or settings
  document, a memory note, a message, a comment) leaves the page as it is, with a notice and a sign-in button, and
  nothing more is loaded. Copy the text, then sign in again. Nothing typed is stored in the browser. The chat window
  opens if the text is in it, and a new API token, recovery codes or an authenticator key are no longer shown.
- `/sign-in`: user name and password, then the authenticator code or a recovery code; one button per SSO
  provider; a failed SSO sign-in comes back with `sso_error`: `failed`, `denied`, `unavailable`,
  `rate_limited`, `not_allowed` (no account may sign in with the identity) or `linked_elsewhere`.
- `/account`: change the password (ends the other sessions), set up or turn off the authenticator app (a QR code,
  then a code to confirm; recovery codes are shown once), and see and end sessions.
- `/tokens`: the account's own tokens: everything it can do, Terraform's scope, or chosen areas (read, or read
  and write), with an expiry of up to a year. A new token is shown once. "Last used" is when the token last made a
  request: a stream that stays open, as the iOS app's, doesn't move it.
- `/accounts` (admins): add accounts (with a password, or SSO only), rename, set a password, remove the second
  factor, unlink SSO identities, delete. The last four end the account's sessions; an administrator unlinking their
  own identity keeps the current one. Deleting revokes the account's API tokens; removing the second factor and
  unlinking leave them.
- **Setting an account's password** asks each time whether to revoke its API tokens as well ("Also revoke API tokens",
  `revoke_tokens` in the API, `--revoke-tokens` on the command line). Off, the default, is for a forgotten password.
  On is for when someone else may have had access; the iOS app then needs a new token.
- **Each of these changes is one transaction** with the sessions it ends and the tokens it revokes, in the console and
  on the command line: all of it is stored, or nothing. In it wisp checks again that who asks is still signed in, and
  for the Accounts page still an administrator. Otherwise nothing is changed, and the answer is 401
  `unauthenticated` or 403 `forbidden`. The same goes for an account's own changes: its password, second factor,
  recovery codes, linked identities and tokens.
- **Open streams** (live updates, chat, playground, a worker's terminal, and the iOS app's) repeat the checks of a new
  request every 5 seconds, without counting as use of the session or token. They end within that time after sign-out,
  revocation, expiry, deletion of the account, or the loss of the permission or the operator. The page then goes to
  sign-in (or stays with the notice above), or stops and shows that the stream has ended. A step-up or a password
  change gives the browser a new session: its streams end too, and connect again by themselves. A message that was sent
  is worked on whatever becomes of the stream.
- Step-up: a sensitive action answered with `reauth_required` or `mfa_required` opens a dialog for the password
  (and the code, when the account has a second factor), calls `POST /auth/reauth` and tries the action again.
  Actions that need the second factor ask only accounts that have one.

`wisp serve --public-url` is the origin the console is served from (default `http://<addr>`; `make serve-dev`
passes Vite's). Unsafe requests must come from it, cookies are Secure when it is https, and SSO redirect URIs are
`<public-url>/api/v1/auth/sso/<provider>/callback`.

**Behind a reverse proxy**, every request comes from the proxy's address, so all visitors would share one network
throttle and one address in the audit log. `wisp serve --trusted-proxies` (or `WISP_TRUSTED_PROXIES`) names the
proxies, as comma-separated CIDR ranges or single addresses, IPv4 or IPv6:

```
wisp serve --public-url https://wisp.example.com --trusted-proxies 192.0.2.10/32,2001:db8::10/128
```

- The default is empty: the client's address is the TCP peer's, and `X-Forwarded-For` is ignored.
- When the peer is in a trusted range, the client is the rightmost `X-Forwarded-For` entry that is not. Entries
  further left come from the client and are not believed. At an empty or malformed entry the walk stops at the
  last address it accepted (the peer, with one proxy). When every entry is trusted, the leftmost one counts.
- The resolved address is what sign-in throttling, sessions, API tokens, the audit log and the access log use.
- Only `X-Forwarded-For` is read, not `Forwarded`, `X-Real-IP` or `CF-Connecting-IP`. Each proxy must append the
  address it saw to the header (or, the first one, replace it).
- An invalid range stops `serve` at start.

**Keep the ranges narrow: name only the proxies.** Anyone who can connect from a trusted range can claim any
address, so they can dodge the sign-in throttle, throttle someone else and forge the audit log. Never use
`0.0.0.0/0` or `::/0`, and don't trust a whole private network that other machines or containers share. If clients
can also reach wisp directly, they must not be in a trusted range.

**Configuration:**

- `sso_provider` resources: `id`, `label`, `issuer`, `client_id`, `client_secret` (a `${NAME}` secret), `scopes`,
  `groups_claim`. Any number of providers: register `<public-url>/api/v1/auth/sso/<id>/callback` at each.
- The `sign_in` settings: `jit` (`email_domains`, `groups`, `tenants`, `hosted_domains`,
  `require_verified_email`; absent means no account is created by SSO) and `sso_second_factor` (an SSO sign-in
  of an account with TOTP on still asks for the code).

```yaml
sso_providers:
  - id: corp
    label: Corp
    issuer: https://login.example.com
    client_id: wisp
    client_secret: ${CORP_CLIENT_SECRET}
sign_in:
  jit: {email_domains: [example.com]}
```

A change to either, or to a secret, rebuilds the sign-in API in place; sessions and tokens are in the database
and carry on. A configuration that can't be used (a client secret that is not set, say) leaves SSO off and
passwords working, and the `signin.sso` health check says why.

**Permissions:** each `/api/v1` route needs `<area>:read` (GET) or `<area>:write` (anything else), the area being the
path's first segment (`config`, `prompts`, `secrets`, `conversations`, `feedback`, `playground`, …). Tokens can be
scoped to some of them. An `admin` holds all of them; an `operator` account holds the few in the table below.

**Accounts are not operators.** An account signs in. An operator is someone the assistant talks to. An account
can be linked to operators, and there are two roles:

| Role | Can |
|---|---|
| `admin` | Everything: configuration, secrets, accounts, every operator's conversations. |
| `operator` | Their operators' conversations (`conversations:read`), feedback on them (`feedback:read`/`write`), their playgrounds (`playground:read`/`write`), their chats (`chat:read`/`write`) and files (`attachments:read`/`write`), their workers and recordings (`workers:read`), their brain sessions (`brain:read`), stored audio (`audio:read`), the overview (`system:read`), the iOS app (`app:read`/`write`: its chat, what is said on Telegram and in the web chat, and what the brain's tools were given and answered, and the workers' terminals, secrets included) and live updates (`watch:read`). |

An admin sets an account's role and operators on the Accounts page, or with `PUT /api/v1/accounts/{id}/access
{"role": "operator", "operators": ["me"]}` (a step-up, like the other account changes). The links are kept in
`account_operators`. Accounts made on the Accounts page or with `wisp account` are admins; an account that a
first SSO sign-in creates is an operator account with no operators (it sees nothing until an admin links some),
unless there is no admin yet. The last admin can't be made an operator or deleted.

**Link an admin to the operator they are.** An admin sees every operator, but speaks only for those the account is linked
to. In the web chat of any other operator, and with a token on the API channel, their words reach the assistant and
allow no worker's permission request ([brain.md](brain.md#workers)). New admins have no link, so link your own
account to your operator on the Accounts page to approve requests in the web chat. The iOS app doesn't check this yet.

What an operator account may not see reads as missing: lists leave other operators out, and a conversation,
feedback comment, playground or worker of another operator is `404`, as if it didn't exist. The iOS app's routes refuse an operator the setup no longer has, even when the account is still linked to it. The console hides
the pages the role can't use (configuration, secrets, accounts, SSO providers, voice, Telegram, health, audit).

**Don't give an operator's id to another person.** Removing an operator from the setup removes nothing kept under
its id: account links, conversations, brain sessions, memory, the iOS app's history and attachments stay. An operator
added under the id again gets all of it back, and the accounts linked before see the operator at once. The console
says so when such an id is typed for a new operator (`GET /api/v1/config/operator/{id}/old-data`).

Browser requests go through the session middleware (cookie, CSRF, same origin). A request with an
`Authorization: Bearer` header goes through the token middleware instead, with no cookies and no CSRF; Terralink
takes tokens only.

## Audit

The audit log is a tamper-evident chain (go-x `auditchain`) in the main database: each event carries the
SHA-256 hash of the one before it, and its details are sealed by the keyring's `audit` purpose.

- **What is recorded:** every sign-in event go-x `auth/webapi` records (logins and failed ones, the second
  factor, sessions, tokens, SSO and identity links), and every request but `GET` and `HEAD` through the API
  (`api.<operation id>`, such as `api.put-resource`) and Terralink (`terralink.put`, …), after it is
  answered: who (account or token), the target (the path's area and the rest, `config` `operator/me`), the
  outcome (`success`, `failure` or `denied`, from the status, with the status text as the reason), the
  address, user agent and request id. Request bodies are never recorded: they may hold secrets. A password set with
  the account's API tokens revoked says how many (`tokens_revoked`, in the details). A sign-in event says why it failed
  in its reason: `account_changed` (the account is no longer as the request found it) and `session_ended` among
  others. A refused SSO sign-in names the identity's subject at the provider.
- **Not recorded:** requests the authentication refuses before they reach the API (webapi counts those);
  requests the API refuses before its handlers: an operator the caller may not see, an upload for an operator
  that doesn't exist or when too many are running (429), and a request whose length is over its limit (413),
  which is refused before its body is read; and what the CLI (`wisp seed`, `wisp account`) does to the
  database directly.
- **Reading it:** `GET /api/v1/audit` (newest first; `action`, `actor`, `outcome`, `target_kind`, `target_id`,
  pages with `before`, the `next_before` of the page before), and `GET /api/v1/audit/verify`, which walks the
  chain and names the first event that was edited, removed or reordered. Admins only. The Audit page shows both.
- **A log from wisp 0.3.0 or earlier** is converted when `wisp serve` first opens it, as the new chain hashes other
  values. In one transaction it checks the old chain, appends every event again in order (same id, fields and details;
  the time to the millisecond), and renames the old tables to `auditchain_events_v1` and `auditchain_prune_v1`. Wisp
  never deletes them: they hold the original hashes. A start that is stopped halfway leaves the old log as it was, and the
  next one begins again.
  - The last converted event is followed by `audit.converted`: its target is the old log's head (the last event's number,
    and its hash in hex), its outcome is `failure` when anything was wrong, and its reason says what.
  - `GET /api/v1/audit/verify` repeats it with every check as `before_upgrade` (`ok`, `events`, `head_seq`,
    `head_hash`, `problem`, `at`), and so does the Audit page. The new chain is intact also when it was made from a
    damaged log, so its own result can't show that.
  - That check also walks the kept old log and compares it with what was converted: its last event, and a digest of
    every row of both tables, kept in `audit.converted`'s sealed details. A difference or a missing table comes as
    `before_upgrade.archive_problem`, and the Audit page says so. An old log that can't be read is not called changed:
    `before_upgrade.archive_unchecked` says why it could not be checked. Without the key the digest can't be read, and a change
    behind the first damaged event of an old log that was already damaged goes unseen. The start doesn't do this walk.
  - A damaged log doesn't stop the start; wisp logs a warning at this and every later start. An event whose details can't be opened keeps the rest and
    gets the detail `unreadable: true`. One that can't be kept as it was, such as one with an address that isn't one, is
    replaced by `audit.unconverted`, whose target is its old number. When events are missing from the old log, those
    after them get lower numbers than before.
  - When the database holds events in both the old and the new tables, wisp refuses to start and changes nothing.
- **Its limit:** the hash is unkeyed, so someone who can rewrite the whole database can rewrite the whole chain;
  keep the head (`head_seq`, `head_hash` from verify) somewhere they can't write to compare later.

## Secrets

Secrets are stored encrypted in the database, as in go-spaceman and go-hallpass, with go-x `keyring` and
`sqlkeystore`:

- **Encryption:** envelope encryption with AES-256-GCM. A key-encryption key (KEK) wraps a data key for each
  purpose.
- **Binding:** each value is sealed with the table, column and row as additional data, so a value moved to
  another row fails to open.
- **The KEK:** read from a file (`WISP_KEK_FILE`, mode 0400, kept outside the data directory) or from `WISP_KEK`.
  Back it up separately from the database. `--dev` creates one in the data directory. Without a KEK, the server
  refuses to start.
- **Child processes:** wisp takes `WISP_KEK_FILE` and `WISP_KEK` out of its own environment before it starts
  anything, so no process it starts has them: the `claude` runs on its host, stdio MCP servers, the Docker CLI, or
  the workers' herdr core and terminals. This keeps the key from being passed around by accident; it is no barrier
  against a process running as wisp's user (the workers and stdio MCP servers do). Such a process can read the key
  file and the `--dev` key, and on Linux the environment wisp was started with (`/proc/<pid>/environ`), which
  still holds `WISP_KEK` or the key file's path. To keep the key from them, they need another user or a container
  that does not have it.
- **Rotation:** not built. The plan is `wisp keys rotate` (not built) to make a new data key, a background job to
  re-seal the old values, and `wisp keys retire` (not built) to remove the old key afterwards.

A secret is a name in environment-variable form (`ORBIT_TOKEN`), with a description, the sealed value, a version
and when it was last rotated. The API is **write-only**:

- Reads return the name, the version and the rotation time, never the value.
- An update with a value rotates it. An update without one keeps it.
- A value can be loaded from a file on the Secrets page (a `.creds` file, a key): kept as it is, line breaks and
  all.

**Where a `${NAME}` is read from**, in order:

1. The store: the secrets above.
2. **The secrets folder:** the file `NAME` in the folder `wisp serve --secrets-dir` (or `WISP_SECRETS_DIR`) names,
   such as Docker's or Kubernetes' `/run/secrets`, read as it is (up to 64 KiB). For credentials the deployment
   already has as files, such as a Pulse client's `.creds`: mount it as `/run/secrets/PULSE_CREDS` and refer to
   `${PULSE_CREDS}`. The file is read at each use, so a changed file counts from the next connection. The Secrets
   page lists the folder's files, marked `file`, read-only; a stored secret of the same name wins.
3. **The environment:** the variable `NAME` of wisp's process, which also suits development.

The key-encryption key stays out of the setup's reach:

- Neither the folder nor the environment gives a name starting `WISP_KEK`.
- The folder neither gives nor lists the file `WISP_KEK_FILE` (or the `--dev` key) leads to, under any name, links
  to it included.
- Nor does it give or list any file whose content is the key, and the environment gives no variable holding it: the
  key the process loaded, the one in `WISP_KEK`, and the one now in the `WISP_KEK_FILE` or `--dev` key file. So a
  copy or a renamed file is refused too, and after the key file is replaced while wisp runs, both the old and the new
  key are.
- The key is recognised only in the forms wisp accepts as a key: base64 of its 32 bytes (standard or URL alphabet,
  padded or not), with white space around it and line breaks in it ignored. Hex, raw bytes, a quoted value and the
  like are not recognised.
- Any key wisp has not loaded, such as one staged to replace the current key, is an ordinary secret. Keep staged
  keys outside the secrets folder.
- When the key file can't be read (missing, no permission, not holding a key), wisp can't tell which key it holds, so
  it refuses every value that reads as a key. Other secrets are not affected. A missing `--dev` key file is normal
  and refuses nothing. wisp warns once, on standard error, when it first refuses a value for this.

A process that has no key at all (no `WISP_KEK_FILE`, `WISP_KEK` or `--dev` key) can't recognise it: keep no key
in the folder that wisp is not told about. An older key that the process never loaded and that is no longer in the
key file is not recognised either.

`wisp chat` without a key-encryption key warns that it reads no stored secrets, only the folder and the
environment.

Each value is opened only when it is handed over. What uses secrets:

- MCP server definitions refer to them as `${NAME}` ([brain.md](brain.md#mcp-servers)). At a launch, the names are
  looked up as above. A server whose secret is found nowhere is left out of the launch, with a problem item; the
  rest still start.
- Claude Code's credential is the secret `CLAUDE_CODE_OAUTH_TOKEN` (or `ANTHROPIC_API_KEY`), stored or a file.
  The brain, the workers, the Front, the memory dreams and the stock-line writer ([voice.md](voice.md)) all get it,
  in their environment only. With it, the runs on wisp's host (the Front, the dreams and the writer) use it instead
  of a Claude Code login there, and an inherited `ANTHROPIC_AUTH_TOKEN` is removed from their environment (so a
  gateway set up that way on the host does not override it). Without it they use that login and wisp's environment.
  With the `bare` setting the Front takes `ANTHROPIC_API_KEY` only. A stored credential that does not open is an
  error: no other takes its place. The API key is not looked at while there is a token.
- The OIDC client secret.
- Gateway tokens, once the gateways exist.

## Configuration as resources

Every part of the setup becomes a resource with an id, a JSON document and a `revision`. The `revision` is the
ETag: updates need `If-Match`, and a stale one is a 412.

| Resource | Id | Notes |
|---|---|---|
| `operator` | `me` | Who the assistant talks to: name, pronouns, languages, zone, persona. |
| `persona` | `default` | Persona bundles. The base personality is the persona `base`. |
| `source` | `telegram_chat` | Each source and its style rules. |
| `status_field` | `activity` | Status fields, their values, hints and do-not-disturb flags. |
| `phrase_list` | `unsayable`, `register` | Patterns the Front checks. |
| `mcp_server` | `orbit` | Claude Code server definition and deny list. |
| `routine` | `morning` | Brain routines: cron, event or state trigger, and a description. |
| `sso_provider` | `google` | An OpenID Connect provider for console sign-in. |
| `settings` | `front`, `brain`, `conversations`, `voice`, `telegram`, `sign_in` | One document each. |
| `prompt` | `front`, `brain` | Versioned, see below. |
| `secret` | `ORBIT_TOKEN` | Write-only, see above. |

**Editing:** the console edits each document as a form, with a JSON tab for the same document. The forms are
generated (`make gen`, `internal/setup/formgen` → `ui/src/lib/forms.gen.json`) from the Go types the setup
decodes into, with their doc comments as help text, so they always match what is checked. Durations are typed as
`90s` or `1h30m` (the document keeps nanoseconds); a reference to a source, persona or MCP server is picked from
the existing ones; a secret field offers the `${NAME}` references; an optional field left empty is taken out of
the document; keys a form doesn't know are kept.

**Storage:**

- Resources: a table keyed by (kind, id), holding the document, the revision, and when and by whom it was last
  changed.
- Prompts: their own tables, as go-spaceman's.
- Writes: each one is checked against the whole setup in its transaction. A source can't be deleted while a
  route names it, and a Pulse reader's MCP server must exist. Each write is audited and recorded in the change
  feed.

**Prompts** keep a draft and immutable numbered versions:

- Saving a draft needs `If-Match`. Publishing makes the draft the next version.
- Rolling back publishes an old body as a new version, and any two versions can be diffed.
- Every Front and brain turn item records the prompt version it ran with, so feedback can be traced to the exact
  text.
- **Built-in updates:** when `wisp serve` starts, a Front or brain prompt whose latest version is an earlier
  built-in text, unedited (its hash is in `front.PastPrompts` or `brain.PastPrompts`) and with no draft open,
  gets this binary's built-in published as its next version. Edited and custom prompts are never replaced.

**Seeding:**

- `wisp seed --setup wisp.setup.yaml` fills an empty database.
- `wisp import` replaces the stored setup.
- `wisp config list|get|put|delete <kind> <id>` reads and changes one resource from the terminal, with the same
  checks as the console, recorded as by `cli`. A running `wisp serve` picks the change up when it restarts.
- `wisp export` writes the stored setup back as YAML.

The current `setup`, `personas` and `operators` tables move into the resources in one migration.

**Applying changes:** the runtime follows the change feed. When an operator's configuration changes, their hub is
rebuilt as soon as it is idle (no turn running). The Front starts a fresh session, and brain sessions in flight
finish with the configuration they started with. The UI shows when a change is waiting for an idle moment.

## Conversations

A **conversation** groups one interaction, so everything that happened in it can be found, read and reviewed
together. Every item gets a `conversation` id next to its span and thread.

**Where a conversation starts:**

- **The operator speaks:** a message on a source with no open conversation for that operator starts one there.
  Later messages on the same source join it while it is open.
- **The brain starts:** a routine, a Pulse event or an API wake that starts a brain session starts a conversation
  with origin `brain`, `event` or `api`. What that session tells the operator belongs to it.
- **A call:** a live source (a call) is one conversation from the moment it goes live until it ends.

**What belongs to it:**

- The Front's turns, deliveries and tasks belong to the conversation of what they answer. A reply sent to another
  source, such as a voice note while driving, stays in the same conversation.
- A brain session started by a Front task inherits the conversation of the message that asked for it. So do its
  tool calls, questions and notes.
- A note that arrives after its conversation has ended starts a new one that `follows` the old one. A job that
  takes a day reads as two linked conversations.

**When it ends:**

- **Text sources:** after a quiet gap. The default is 30 minutes, set per source in `settings/conversations`. Each topic of
  the iOS app has its own conversation.
- **Calls:** when the call ends.

A conversation has an id (a ULID), the operator, its origin and first source, its start and last activity, its
state (`open` or `ended`), what it follows, and a `playground` flag. Once it ends, a short summary for the list is
made from its items: the first message or wake, how many turns and brain sessions, cost, and any problems. No
model call is needed.

**How long it is kept:** `keep` in `settings/conversations` (such as `2160h` for 90 days; none by default keeps
everything). Every hour, conversations that ended longer ago than that are deleted with their items; those with
feedback are kept for review. When a brain thread is left with no item, its finished workers go too: their
recordings, settings and working directories. Each prune is an audit event (`conversations.prune`, by the
system). Spoken audio belongs to the voice-line cache, not to conversations, so it stays.

**In the UI:**

- **Conversations:** a list, filterable by operator, source, origin, date, feedback and problems.
- **Conversation page:** a timeline of every item, nested by span: messages, Front turns with their envelope and
  output, tasks, brain sessions with their thinking and tool calls, notes, and deliveries.
  - A brain session starts closed, as its purpose, state, numbers (turns, tool calls, time, cost) and last word,
    with a link to its page on the Brain page; open, it shows how it started on one line, then its turns, wakes,
    notes and problems in the order they happened (restores in a row as one line).
  - A turn shows its time, duration, cost and tool calls; its envelope behind a toggle; each tool call on one line
    with its arguments, an error badge and its duration (a failed one opens with its input and output); and its
    result in a box.
  - JSON (a tool call's input and output, with JSON inside an MCP result's text opened too, and an item's raw
    record) shows as a tree that folds, two levels open, long strings clipped, or as formatted JSON, with a copy
    button; in the Steps table a tool call's output is summed up by its keys.
  - Prose reads in the UI font, code and records in mono; problems are alerts; times are 24-hour; an item's
    feedback and raw-record buttons show on hover or focus.
- **Live:** while a conversation is open (not ended) its page shows a **Live** badge and, every 3 s while the tab
  is visible, asks `GET /conversations/{id}?after=<item id>` for the newer items. It reaches back 10 s, since
  items are written in batches, and drops the ones it has. It stops when the conversation ends.
- **What the models were sent:** each Front session the conversation's turns ran in (a session spans many
  conversations, so the API returns them beside the items, as `sessions`) and each brain session, with the system
  prompt it was given behind a toggle. Envelopes, outputs, tool calls and raw records are highlighted
  (`@tanstack/highlight`, as in go-spaceman): JSON for records, Markdown for prompts, tags for envelopes.

## Feedback

Operators review conversations and leave feedback, and that feedback drives changes to the prompts.

- **Scope:** feedback is on a conversation, or on one item in it (a delivery, a note, a tool call).
- **Content:**
  - a rating: good or bad;
  - labels from a fixed, editable list, such as `tone`, `too long`, `wrong source`, `wrong fact`,
    `should not have asked`, `missed it`, `too slow`;
  - a comment.
- **Replies:** comments can be answered, so a thread can hold a question and its answer.
- **State:** each piece of feedback is `open`, `acknowledged`, `resolved` or `won't fix`, with a resolution note.
  A resolution can name the prompt version or commit that fixed it.

The **Feedback** page lists open feedback across conversations, newest first, with a count in the navigation.

**Reading it back:** feedback is read through the API or from the terminal:

- `wisp feedback list --open` lists open feedback.
- `wisp feedback show <id>` prints the conversation as Markdown, with its items, prompt versions and the feedback
  in place.
- `wisp feedback resolve <id> --note …` resolves it.

A prompt change made from feedback goes through a prompt draft. The resolution names the published version.

## Playground

The playground is a page for trying the assistant without the gateways. It talks to the real hub of an operator
you choose. Its deliveries come back to the page instead of going to Telegram or the desktop, and its
conversations are flagged `playground`.

**Sources:** one chat at a time, with a switcher over the sources the setup defines; a source not shown counts its
unread deliveries (a brain note may go anywhere). Each source's chat looks like the source:

| Source | You send | You see |
|---|---|---|
| Telegram chat | text and files | the replies, styled as a chat |
| Telegram voice note | a transcript, with a speech-to-text confidence | the voice note's text and its audio tags |
| Telegram call / video call | lines of the call, with start and end | the live replies (three short sentences at most) |
| Desktop companion | typed text or a push-to-talk transcript | the spoken line and the bubble |
| Web chat, API | text and files | the replies |

**Files:** written sources take files, as the web chat does ([gateways.md](gateways.md#files)): they are kept
for the operator, so the playground's brain can look at them or hand them to a worker.

Real speech to text and text to speech come with the gateways, through go-x `speech`.

**Controls:**

- **Status:** the fields computed from states and events (read-only), and the fields set directly as a JSON object
  (field → value), with the setup's status fields and their expressions listed for reference. The Front refuses a
  field or value it does not know, and a computed field cannot be set directly (front.md, "Status from states and
  events").
- **World:** set a Pulse state or send an event. Both feed the computed status, and the brain when it runs.
- **Brain:** wake a session, and see the operator's brain sessions with their holds.

**Trace:** a pane follows the playground conversation's items live, and every conversation in it can be reviewed
and commented on as above.

Brain sessions in the playground use the operator's real MCP servers. The page says so. A "brain off" switch
handles tasks the way `wisp chat --brain=false` does, printing them instead of running them.

**How it runs:** `wisp serve` keeps one playground assistant running per operator (`--playground=false` turns the
playground off). It starts them all when it starts, so the page is ready and the Front's session is warm before
the first message.
- **One session until cleared.** The playground's Front session isn't replaced when idle, and its conversations
  don't end on a quiet gap.
- **Clear playground** (`POST …/clear`) ends (saves) its conversations, empties the chat and starts again from
  the stored setup with a new session; the page links the saved conversations. The status set directly and the
  states set from the page carry over. Switching the brain on or off clears too (`POST …/start` with `brain`).
- **A setup change** (a resource, a published prompt or a secret) doesn't interrupt the session: the chat and the
  header say the setup changed, and clearing picks it up.
- **Prompts** (`GET …/prompts`) shows the Front session's system prompt and model, the one clearing would use when
  the setup changed, and the brain's.

The page sends messages, status and calls (`/send`, `/status`, `/live`), sends states and events (`/state`,
`/event`), drives the brain (`/brain/wake`, `/brain/sessions`), and follows `/api/v1/playground/{operator}/events`,
a Server-Sent Events stream of everything in the run:
- what the page sent (messages, calls, status, brain events, states and wakes);
- every turn's deliveries, tasks and problems, including the turns the brain's notes cause;
- the brain's own items: its wakes, tool calls, notes, holds and problems (not its envelopes: the conversation view
  has them);
- clears and setup changes.

The chat shows the tasks and the brain's items between the messages, in the chat the task was asked in, or in
every chat for a session that an event or a routine started. The stream is the operator's, not one run's: it keeps
the last 500 events since the last clear and replays them, so a page that comes back shows everything again.
Events are numbered in order; the numbers start at the Unix time in milliseconds at which wisp began the log, so
they are higher after a restart, and `after` (or `Last-Event-ID`) with a number not given yet replays all that is
kept. The stream begins with a `log` event (`{"start": …}`), by which the page sees a restart and drops what the
earlier run showed.

The playground's conversations are tracked apart from real ones, so a real message never joins a playground
conversation. `wisp chat` and the playground run the same assistant code; both take the brain's credential and the
MCP servers' `${NAME}` values from the secrets store first, then from the secrets folder and the environment.

## Terraform

Terraform manages the configuration through Terralink (`terraform-provider-terralink`, SDK `v0.2.0`), as go-orbit
PR #40 tried it. There is no provider of our own.

- **The link:** go-wisp publishes a Link named `wisp` under the API prefix (`/api/v1/.well-known/terralink` and
  `/api/v1/terralink/…`). It is off unless `wisp serve --terralink`. Discovery and schemas are readable without
  signing in; every other call needs the API token (or, in `--dev`, a call from this machine).
- **Handlers:** they call the same stores as the API, so the whole-setup check, the revision check and the change
  feed behave the same.
- **Configuration resources:** one type per kind (`tl_wisp_operator`, `tl_wisp_persona`, `tl_wisp_source`,
  `tl_wisp_status_field`, `tl_wisp_phrase_list`, `tl_wisp_mcp_server`, `tl_wisp_routine`,
  `tl_wisp_settings`), all with the same attributes: `id`, `document` (the resource's JSON, from `jsonencode`;
  stored exactly as sent), an optional `position`, and a computed `revision` that is sent back as `If-Match`. A
  document's own `id` (or a status field's `name`) must equal the resource's id. Import is supported.
- **Prompts:** `tl_wisp_prompt` manages the latest published version of `front` or `brain`. An apply publishes
  the body as the next version unless it is already the latest. Deleting it only stops managing it.
- **Secrets:** `tl_wisp_secret` has a write-only `value` with a `value_version`. Bumping the version sends a new
  value. The value never appears in state, plans or logs.
- **Tests:** the `linktest` conformance suite runs with the Go tests (43 checks). A real Terraform run comes when
  the provider can be released again.

```hcl
provider "tl" {
  link     = "wisp"
  endpoint = "https://wisp.example.com/api/v1"
  headers  = { Authorization = "Bearer ${var.wisp_token}" }
}

resource "tl_wisp_mcp_server" "notes" {
  id       = "notes"
  document = jsonencode({ type = "http", url = "https://notes.example.com/mcp",
                          headers = { Authorization = "Bearer $${NOTES_TOKEN}" },
                          deny = ["delete_note"] })
}

resource "tl_wisp_secret" "notes" {
  id            = "NOTES_TOKEN"
  value         = var.notes_token   # write-only
  value_version = 1
}

resource "tl_wisp_prompt" "brain" {
  id   = "brain"
  body = file("prompts/brain.md")
}
```

## Web UI

The UI uses go-spaceman's stack with go-orbit's colours.

**Stack:**

- React 19, Vite 8, TanStack Router (file routes), Query and Form, all as in go-spaceman.
- Mantine 9 components and Tabler icons.
- openapi-fetch with types generated from the OpenAPI document.

**Look:** a Mantine theme built from go-orbit's tokens:

- surfaces from `#0F1115` to `#212632`, an indigo accent (`#6366F1`), and the time, location, urgent and MCP
  accents;
- Inter and JetBrains Mono;
- dark by default, with a light scheme behind a toggle, as go-spaceman has.

**Layout:**

- **Shell:** go-spaceman's: a slim top bar (live-feed badge, scheme toggle, account menu) and a collapsible
  sidebar. On every page, the chat: a messenger bubble at the bottom right that opens a resizable window, talking
  to an operator's live assistant ([gateways.md](gateways.md#web-chat)).
- **Navigation:**
  - Overview;
  - Conversations;
  - Feedback, with a count of open feedback;
  - Playground;
  - Brain: what the brain did, has planned and is doing:
    - the period's numbers (24 hours, 7 days or 30 days, `GET /brain/stats`): sessions by origin, turns with
      their failures and times, tool calls, cost, notes, workers, problems and advice;
    - Scheduled: every session's `wake_at` timer ("at 19:00, remind me…"), every cron routine's next run and every
      question's deadline, by time, and what sessions wait on (events, states, workers); the routines on events
      and states below it (`GET /brain/live`, whose brains carry their `routines` with `next`);
    - the open sessions; turns by hour and what woke the brain (triggers); recent problems and advice;
    - every tool called, with its calls, failures and average and longest time (`ToolCall.duration_ms`, from
      the call to its result in the stream);
    - every brain session, newest first, with its purpose, origin, turns, tool calls and failures, time working,
      cost, problems and outcome, filtered by origin, state or problems (`GET /brain/sessions`, playground ones
      on request);
    - each live assistant's Pulse feed, world and, for admins, a wake (`POST /brain/wake`).

    A session opens on its own page (`/brain/sessions/{thread}`, `GET /brain/sessions/{thread}` with its items
    and, while it runs, its holds): its steps in order (start, wakes, turns, tool calls, notes, holds, problems,
    advice, workers, end), each with its time, time since the start and how long it took, opening to its record;
    the turns in full as a conversation shows them; its facts, what it waits on and its tools. Live assistants
    run once Telegram is enabled or the web chat is first used;
  - Workers: the brain's workers, each with its terminal (live while it runs, a replay after, an asciicast
    download), which conversations also show inline ([brain.md](brain.md#workers));
  - Operators, under the form: the iOS app's ended talks, where each went, why and what deciding it cost
    ([ios-app.md](ios-app.md#sorting-and-naming-a-talk));
  - Voice: both speech sides, the system lines and the stored voice lines;
  - Telegram: the account's state, its login and log-out, and the operators found ([gateways.md](gateways.md));
  - Health: the checks and their recent changes;
  - a **Configuration** hub: Operators, Personas, Front, Brain, Sources, Status, Phrases, Prompts, MCP
    servers, Routines, Settings (one tab per settings document, the open one in the URL: `?doc=voice`);
  - an **Access** hub: Accounts, API tokens, Secrets, SSO providers;
  - Audit: the audit log, filtered, with a check of its chain (admins).

**Pages:**

- Lists are tables. Editing happens in forms that send `If-Match`, and a conflict offers to reload.
- A form whose document has groups (an object, or a list or map of objects: a voice's `tts` and `stt`, an
  operator's `pulse`) shows each group on its own tab, after a General tab with the plain fields.
- Prompts have go-spaceman's draft card with publish, version list, diff and roll back.
- Secrets show their name, version and rotation time, with a write-only field to set a new value.
- The change feed keeps open pages current.
- Worker terminals are ghostty-web (WebAssembly; the UI's CSP allows `'wasm-unsafe-eval'` for it), watch-only.

**Build:**

- The source is in `ui/`, and Vite builds to `ui/dist`.
- `ui/embed_ui.go` (build tag `embedui`, as go-spaceman's) embeds the build. Without the tag, the binary serves a
  "UI not built" page. Released binaries are built with the tag: GoReleaser runs `make ui` first.
- `make ui` builds it, `make build` builds only the binary, without the UI, and `make serve` builds both and runs
  the console. `ui-check` runs `tsc`, the Vitest tests, the drift check of the generated types and the build.
- `make third-party-licenses` writes the licence texts of what the UI embeds (`npm.txt`) and of Go and the Go modules
  in the binary (`go/`, alone: `make go-licenses`) to `third_party_licenses/`; the release archives ship them.

## Health and metrics

**Health.** `wisp serve` keeps go-x `health` checks of what it depends on, run every 15 s:

| Check | Required | What |
|---|---|---|
| `db` | yes | the database answers |
| `data.writable`, `data.disk` | yes | the data directory is writable, with 10 GB free |
| `app_log.db` | no | the iOS app's log can use its own handle on the database (`degraded`, `failed`) |
| `app_log.clock` | no | no row of that log is dated more than a minute ahead of the clock (`ahead`, with the operator and the time) ([ios-app.md](ios-app.md#ids-and-time)) |
| `app_log.other_channels` | no | what is said on Telegram and in the web chat reaches that log (`behind`: it can't be written now, or writing it has taken over 30 s, and the rows come later) ([ios-app.md](ios-app.md#rows-from-other-channels)) |
| `app_log.inner` | no | the brain's work reaches that log (`left_out`: rows of it broke the write in the last 24 hours, or since the last start, and are left out for good) ([ios-app.md](ios-app.md#inner-rows)) |
| `app_log.talks` | no | the small model sorts the iOS app's talks (`unsorted`: it failed for the last 3 or more, which got topics with their first words) ([ios-app.md](ios-app.md#sorting-and-naming-a-talk)) |
| `voice.tts`, `voice.stt` | no | the provider's health from `speech.Resilient` (healthy, on the fallback, down), and `off` when voice is not configured |
| `telegram` | no | the account's state: degraded unless off or logged in, and `not_started` while its start is tried again ([gateways.md](gateways.md)) |
| `signin.sso` | no | the stored SSO configuration is in use (degraded when it can't be, with the reason) |
| `assistants` | no | the live assistants started, each with all its brain's MCP servers (`not_started`, `mcp_missing`); a failed start is tried again ([brain.md](brain.md)) |
| `mcp` | no | every MCP server checked (below) connects and lists its tools (`unreachable` names those that don't) |

`GET /healthz` and `GET /readyz` answer without sign-in (for a load balancer or container probe): `/healthz`
says only `ok`; `/readyz` has the overall state and each check's name, state and public code, never the error
details. `GET /api/v1/health` (area `health`) has the details, and the console's **Health** page shows them:
each check's state, since when, its last error, and the recent changes.

**MCP servers.** wisp checks the setup's MCP servers itself (`internal/mcpcheck`): it resolves a server's
secrets, connects as an MCP client and lists its tools, within 15 s. The result is the state (`ok`, `failed`,
`missing_secret`, `untested`), the error (with the server's secret values taken out), the tools, the latency and
what uses the server (`brain`, `workers`, `pulse:<operator>`).

- HTTP and SSE servers are checked at start, every 5 minutes, and 2 s after a setup or secret change.
- A stdio server is checked only on request, since that runs its command on wisp's host; the brain runs it in its
  container, which may differ. Until then it is `untested`, which the `mcp` check ignores.
- `GET /api/v1/health/mcp` (area `health`) lists the last results; `POST /api/v1/config/mcp_server/{id}/check`
  (area `config`, write) checks one now. The **Health** page lists every server with a **Test** button, and the
  **MCP servers** page shows each one's state, with its tools and a **Test** button in its editor.

**Metrics.** go-x `metrics` on a private Prometheus registry with namespace `wisp`: build info, readiness, the
HTTP, store, job and health families, and Wisp's own:

| Family | Labels |
|---|---|
| `wisp_front_turns_total`, `wisp_front_first_words_seconds`, `wisp_front_turn_seconds` | `operator`, `result` |
| `wisp_brain_turns_total`, `wisp_brain_sessions_active` | `operator` |
| `wisp_speech_requests_total`, `wisp_speech_latency_seconds` | `side` (`tts`, `stt`), `provider`, `result` |
| `wisp_speech_characters_total`, `wisp_speech_audio_seconds_total` | `provider` (what is billed) |
| `wisp_voice_lines_total` | `result` (`hit`, `miss`) |
| `wisp_telegram_messages_total` | `direction`, `kind` |
| `wisp_telegram_calls_total`, `wisp_telegram_calls_active`, `wisp_telegram_call_seconds` | `direction`, `result` |

`GET /metrics` serves them to an API token with `metrics:read` (Prometheus' `authorization` with a bearer
token). `--metrics-addr` also serves them without authentication on a separate listener, for a scraper on the
same host or network.

## Order of work

1. **Data:**
   - one migration for the resources, prompts with versions, secrets (`sqlkeystore`), conversations, feedback,
     and the change feed;
   - seeding, import and export moved onto the resources.
2. **Conversations in the runtime:** ids on every item; the hub and the brain open, join and end conversations;
   prompt versions on turn items.
3. **`wisp serve` with the API:**
   - the configuration resources, prompts, secrets, conversations, items, feedback, brain sessions and the
     playground endpoints;
   - the change feed;
   - token auth.
4. **The UI:** the shell and theme, conversations and feedback, the configuration and access pages, then the
   playground.
5. **Sign-in** with go-x `auth/webapi` and `auth/sqlstore`: accounts, sessions, second factor and tokens are
   built, and so are SSO providers, the `sign_in` settings and linking SSO identities to your own account.
6. **Terralink.**

Requested from go-x so far:

- `auth/sqlstore`;
- `auth/webapi`;
- `claude/headless` `WithLaunch`.

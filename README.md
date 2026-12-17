# Focus Timer

A small, self-hosted, multi-user focus timer. The server owns every session, so
a countdown keeps running when the tab closes, survives process restarts, and
stays identical on every device you sign in on. Todoist tasks can be timeboxed
and the finished focus time is written back as a task comment.

One Go binary serves a JSON API and an embedded, no-build PWA. SQLite is the only
stateful dependency. Authentication is delegated to a single OIDC provider;
there are no local passwords.

## Features

- **Server-authoritative sessions** — start, extend, or abandon a session; the
  server computes the end instant and a 2-second sweeper finalizes it even with
  no browser connected.
- **Multi-device live state** — Server-Sent Events push the snapshot and every
  transition to all devices of an account. Responses include `server_now`, so
  client clock skew cannot desynchronize the countdown.
- **One active session per account** — enforced by a partial unique index and
  surfaced as `409 Conflict`; replacing a session abandons the previous one.
- **OIDC login** — discovery at startup, authorization-code flow with state,
  nonce, and PKCE, optional group or email allow-list, signed
  `HttpOnly; Secure; SameSite=Lax` session cookie.
- **Todoist per user** — OAuth connect, encrypted tokens at rest (AES-256-GCM),
  task list filtered by `TODOIST_FILTER` plus free-text search, planned-duration
  mapping, and idempotent write-back with retries.
- **Web Push** — VAPID keys from the environment, one push per subscribed
  device at session end, dead endpoints pruned; in-page chime and browser
  notification while a tab is open.
- **Container-first** — non-root distroless image, multi-arch CI release to
  GHCR, configuration entirely from the environment.

## Architecture

```
cmd/focusd          wiring, startup, graceful shutdown
cmd/vapidgen        one-off VAPID key generator
internal/config     environment parsing and aggregated validation
internal/store      SQLite, embedded migrations, typed access, token vault
internal/auth       OIDC provider, cookie sessions, middleware
internal/sessions   lifecycle service, sweeper, SSE hub
internal/todoist    OAuth, REST client, write-back worker
internal/push       VAPID validation, fan-out, pruning
internal/httpapi    routes, handlers, middleware, embedded UI
ui/                 index.html, app.js, styles.css, sw.js, manifest, icons
```

Data model: `users` keyed by `(issuer, subject)`; `sessions` with a partial
unique index on active rows; `todoist_accounts` holding only encrypted tokens;
`push_subscriptions` keyed by endpoint. SQLite runs in WAL mode with a 5-second
busy timeout and foreign keys enabled; migrations are embedded and applied once.

## HTTP routes

| Method | Route | Auth | Purpose |
| --- | --- | --- | --- |
| GET | `/` | yes | App shell (embedded PWA) |
| GET | `/auth/login` | no | Begin OIDC login (state, nonce, PKCE) |
| GET | `/auth/callback` | no | Validate the authorization response and set the session cookie |
| POST | `/auth/logout` | no | Clear the cookie and redirect to the provider's end-session endpoint when advertised |
| GET | `/healthz` | no | Readiness: database ping |
| GET | `/api/state` | yes | User, active session, Todoist status, duration defaults, `server_now` |
| GET | `/api/events` | yes | SSE: `snapshot`, `session.started`, `session.extended`, `session.ended`, `ping` |
| POST | `/api/sessions` | yes | Start a session (`task_id`, `task_title`, `note`, `duration_s`, `replace`) |
| POST | `/api/sessions/{id}/extend` | yes | Extend by `additional_s` |
| POST | `/api/sessions/{id}/abandon` | yes | Abandon before expiry |
| GET | `/api/history` | yes | Sessions newest first plus daily completed totals (`limit`, max 200) |
| GET | `/api/tasks` | yes | Todoist tasks; `q` searches; `connected:false` when disconnected |
| GET | `/todoist/connect` | yes | Begin Todoist OAuth |
| GET | `/todoist/callback` | yes | Exchange the code and store the encrypted token |
| POST | `/todoist/disconnect` | yes | Mark the account disconnected; local sessions are untouched |
| GET | `/api/push/public-key` | yes | VAPID public key for the browser |
| POST | `/api/push/subscribe` | yes | Store/refresh a device subscription |
| DELETE | `/api/push/subscribe` | yes | Remove a device subscription |

Static PWA assets are public: `/static/*`, `/icons/*`, `/sw.js`,
`/manifest.webmanifest`. All non-GET requests are checked for same-origin
(`Origin` / `Sec-Fetch-Site`).

## Configuration

Every setting comes from the environment. Missing or malformed values are
reported together at startup, naming keys but never values. The process exits
non-zero.

| Variable | Required | Default | Notes |
| --- | --- | --- | --- |
| `PUBLIC_URL` | yes | — | Absolute `https://` URL; used for redirects and logout |
| `OIDC_ISSUER` | yes | — | Issuer URL; discovery is fetched at startup |
| `OIDC_CLIENT_ID` | yes | — | Confidential OIDC client id |
| `OIDC_CLIENT_SECRET` | yes | — | Secret; never logged |
| `OIDC_REDIRECT_URL` | no | `${PUBLIC_URL}/auth/callback` | Must be absolute `https://` |
| `OIDC_ALLOWED_GROUP` | no | — | Admit only tokens whose `group`/`groups` contains it |
| `OIDC_ALLOWED_EMAILS` | no | — | Comma-separated allow-list (case-insensitive) |
| `SESSION_SECRET` | yes | — | HMAC key for session cookies |
| `TOKEN_ENCRYPTION_KEY` | yes | — | Base64 32 bytes; AES-256-GCM key for Todoist tokens |
| `TODOIST_CLIENT_ID` | yes | — | Operator's Todoist OAuth app id |
| `TODOIST_CLIENT_SECRET` | yes | — | Todoist app secret |
| `TODOIST_REDIRECT_URL` | no | `${PUBLIC_URL}/todoist/callback` | Must be absolute `https://` |
| `TODOIST_FILTER` | no | `today \| overdue` | Todoist filter for the default task list |
| `VAPID_PUBLIC_KEY` | yes | — | Base64url P-256 public key |
| `VAPID_PRIVATE_KEY` | yes | — | Base64url P-256 private key |
| `VAPID_SUBJECT` | yes | — | `mailto:` or `https:` contact |
| `DEFAULT_DURATION` | no | `25m` | Go duration |
| `MIN_DURATION` | no | `1m` | Minimum start and extension amount |
| `MAX_DURATION` | no | `8h` | Maximum start and extension amount |
| `LISTEN_ADDR` | no | `:8080` | HTTP listen address |
| `DATA_DIR` | no | `/data` | Directory holding `focus.db` |
| `TZ` | no | `UTC` | IANA zone for daily history totals |

Generate the secrets:

```bash
openssl rand -base64 48    # SESSION_SECRET
openssl rand -base64 32    # TOKEN_ENCRYPTION_KEY
go run ./cmd/vapidgen      # VAPID_PUBLIC_KEY / VAPID_PRIVATE_KEY
```

### OIDC client setup

Create a confidential (server-side) client at your provider with:

- Redirect URI: `${PUBLIC_URL}/auth/callback`
- Grant: authorization code with PKCE
- Scopes: `openid profile email`
- If you use `OIDC_ALLOWED_GROUP`, make sure the ID token carries a `groups`
  array (or a scalar `group`) claim.

Any provider with a standard discovery document works; there is no
provider-specific code.

### Todoist OAuth app setup

1. Create an app in the [Todoist developer console](https://developer.todoist.com/appconsole.html).
2. Set the redirect URL to `${PUBLIC_URL}/todoist/callback`.
3. Request the `data:read_write` scope.
4. Put the app's client id and secret in `TODOIST_CLIENT_ID` and
   `TODOIST_CLIENT_SECRET`.

Each user then connects their own account from the app. Tokens are encrypted at
rest and never returned to clients. A `401` from Todoist marks the account
disconnected, keeps local sessions, and the UI offers a reconnect.

### Web Push

Browsers need an installed PWA for push on iOS (16.4+); Android and desktop
Chrome/Edge support it in the browser. Generate the VAPID pair with
`go run ./cmd/vapidgen` and keep the private key secret.

## Run the container

```bash
podman build -t focus-timer:local .
podman run --rm -p 8080:8080 \
  -v focus-data:/data \
  -e PUBLIC_URL=https://focus.example.com \
  -e OIDC_ISSUER=https://id.example.com \
  -e OIDC_CLIENT_ID=focus-timer \
  -e OIDC_CLIENT_SECRET=... \
  -e SESSION_SECRET=... \
  -e TOKEN_ENCRYPTION_KEY=... \
  -e TODOIST_CLIENT_ID=... \
  -e TODOIST_CLIENT_SECRET=... \
  -e VAPID_PUBLIC_KEY=... \
  -e VAPID_PRIVATE_KEY=... \
  -e VAPID_SUBJECT=mailto:ops@example.com \
  focus-timer:local
```

`PUBLIC_URL` must be HTTPS; terminate TLS in front of the container (for
example with Caddy or your ingress) and point the probe at
`http://container:8080/healthz`. Persistent state lives in the mounted volume at
`/data`; the process runs as `nonroot` and the image has no shell.

Published images:

- `ghcr.io/<owner>/focus-timer:main` — every push to `main`
- `ghcr.io/<owner>/focus-timer:1.2.3`, `:1.2`, `:latest` — a `v1.2.3` tag
- `linux/amd64` and `linux/arm64`

Releases are built by `.github/workflows/release.yml` using `GITHUB_TOKEN`
(`packages: write`) and buildx cross-compilation; no registry password is
stored.

## Development

```bash
go build ./...
go vet ./...
gofmt -l .
go test -race ./...
```

CI runs the same checks on pull requests and `main`. Tests use `httptest`
providers for OIDC, Todoist, and push, plus a fake clock for sweeper tests; no
external service is needed.

The frontend is plain ES modules and needs no build step. `go build` embeds
`ui/`; asset URLs carry the build version for cache busting, and the service
worker serves the shell network-first.

## Installing the PWA

- **iPhone/iPad (iOS 16.4+)**: open the site in Safari, tap Share → Add to Home
  Screen, open the installed app, sign in, and enable alerts.
- **Android (Chrome)**: menu ⋮ → Install app (or Add to Home screen), then open
  it and enable alerts.

The app shows platform-specific guidance when it is not running installed.

## Operational notes

- `/healthz` returns `200` only when the database answers; use it for readiness
  and liveness probes.
- On SIGTERM the server stops accepting requests, closes SSE streams, stops the
  sweeper and write-back worker, finishes in-flight push/write-back work, and
  closes SQLite. An active session stays active across the restart with the same
  start and end instants.
- Logs are JSON on stdout. Known secrets are redacted, query strings are never
  logged, and tokens are never serialized into responses.
- The workload assumes a small number of users and a single instance. SQLite is
  the only store; cookie sessions cannot be revoked before their 7-day expiry
  (logout clears the cookie).

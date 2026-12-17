# Design

## Context

Greenfield repository. The application is one Go binary serving an embedded PWA and a JSON API, with SQLite as the only stateful dependency. Runtime integrations are an external OIDC provider, Todoist's OAuth and REST endpoints, and browser push services. Deployment is out of scope beyond the container image contract; the operator supplies configuration and a volume.

See `proposal.md` for motivation and `specs/` for the behavior contract. This document records the implementation approach and the alternatives that were rejected.

## Goals / Non-Goals

**Goals:**

- One process, one binary, no background workers or separate queue, deployable as a small non-root container.
- A session's expiry is correct with zero clients connected and across restarts.
- Per-user isolation by construction: every query is keyed by account, every secret is encrypted at rest.
- Standard-library-first Go with a short, auditable dependency list suitable for a public repository.
- A PWA frontend with no build step, so `go build` produces the whole artifact.

**Non-Goals:**

- Teams, sharing, leaderboards, or any cross-account visibility.
- Charts/analytics beyond the session list and daily totals required by the specs.
- Native mobile or desktop clients; Web Push covers background alerts.
- Offline session start; the app requires the server (that is the point).
- Kubernetes manifests, Helm charts, or ingress configuration.
- Todoist project/task mutation beyond comment write-back.

## Decisions

### Server-authoritative expiry via a periodic sweeper

A single sweeper goroutine runs every 2 seconds:

```sql
SELECT id FROM sessions
 WHERE ended_at IS NULL AND started_at + planned_s <= now
```

Each match is transitioned to `completed`, then queued for notification and write-back. Alternatives:

- **Per-session `time.AfterFunc`** — fast, but timers are lost on restart and must be rebuilt; two code paths for expiry. Rejected.
- **Client-side countdown** — breaks the core cross-device promise and stops when tabs close. Rejected.

The 2-second granularity makes an end up to ~2s late, which is invisible to users. The sweeper is idempotent: a conditional `UPDATE ... WHERE ended_at IS NULL` guarantees a session transitions once even if two ticks overlap or two replicas ever ran.

### Absolute UTC timestamps, server time in every payload

Sessions store `started_at` and the derived end as Unix seconds. API responses and the SSE snapshot include `server_now`; the client computes `ends_at - server_now + (performance.now() delta)`. Device clock skew therefore cannot desynchronize devices. The sweeper compares against the server clock only.

### State model

```sql
users(id PK, issuer, subject, email, created_at, UNIQUE(issuer, subject))
todoist_accounts(user_id PK REFERENCES users, token_enc BLOB, scope, connected_at, disconnected_at)
sessions(id PK, user_id, task_id, task_title, note, started_at,
         planned_s, ended_at, outcome, writeback_state, writeback_attempts)
push_subscriptions(id PK, user_id, endpoint UNIQUE, p256dh, auth, user_agent, created_at)

CREATE UNIQUE INDEX one_active_session ON sessions(user_id) WHERE ended_at IS NULL;
```

- `outcome` is `completed` or `abandoned`; the value is set at transition, never mutated.
- `writeback_state` is `none` (no task or abandoned), `pending`, `sending`, or `done`.
- `task_title` is a snapshot so history survives Todoist edits (see `todoist-integration`).
- The partial unique index makes "one active session" a database invariant rather than an application check. A conflicting insert surfaces as a unique violation and is mapped to `409`.

SQLite runs in WAL mode with a 5s busy timeout and `foreign_keys=ON`. Migrations are embedded SQL applied at startup inside a transaction, tracked in `schema_migrations`.

### Authentication: OIDC + signed cookie

`coreos/go-oidc` and `golang.org/x/oauth2` with discovery at startup. A confidential client (secret from env), PKCE, state and nonce stored in short-lived cookies scoped to `/auth`. Access is gated by an optional allowed group or email list read from the ID token claims; when unset, any identity the provider authenticates is admitted.

The application session is a signed cookie (`HMAC-SHA256` over `user_id|issued_at|expiry`) keyed by `SESSION_SECRET`, `HttpOnly`, `Secure`, `SameSite=Lax`, 7-day TTL. Alternatives:

- **Server-side session table** — enables instant revocation, adds a read on every request and a cleanup job. Rejected for v1; logout plus a short TTL is the trade-off, recorded under risks.
- **Encrypted cookie** — unnecessary, the payload holds no secrets.

CSRF uses `SameSite=Lax` plus a same-origin check (`Origin` / `Sec-Fetch-Site`) on all non-GET requests; no token plumbing. Login redirects validate that `return_to` is a local path.

### Secrets: AES-256-GCM token vault

`TOKEN_ENCRYPTION_KEY` (base64, 32 bytes) feeds AES-256-GCM. Each Todoist token is stored as `version || nonce || ciphertext`; the version byte leaves room for key rotation. Tokens are decrypted only inside the Todoist client call, never serialized into API responses or logs. The store type exposes `GetTodoistToken(userID)` rather than returning rows, so a handler cannot accidentally leak ciphertext or plaintext.

### Todoist OAuth and write-back

Authorization-code flow against one operator-registered Todoist app: `TODOIST_CLIENT_ID`, `TODOIST_CLIENT_SECRET`, `TODOIST_REDIRECT_URL`, scope `data:read_write`, `state` in a cookie. Todoist tokens do not currently expire, so no refresh path is implemented; a `401` marks the account disconnected and the UI offers reconnect.

Task reads use Todoist REST v1 (`/api/v1/tasks` with the configured filter, plus a search query), converting Todoist `duration` into seconds when present.

Write-back runs in the sweeper path once per completed session with a task:

1. `UPDATE sessions SET writeback_state='sending' WHERE id=? AND writeback_state='pending'` (claims the work).
2. Post a comment: `Focused 27m of 25m planned. <note> [focus-timer #<id>]`.
3. On success set `done`; on transient failure set `pending` with an incremented attempt count and capped exponential backoff; on auth failure mark the account disconnected and leave the session `pending`.
4. Before retrying after an ambiguous error (timeout), list recent task comments and skip posting if the marker `[focus-timer #<id>]` is already present.

The marker gives idempotency without a separate outbox table. Abandoned sessions and sessions without a task are `none` and are never sent.

### Live updates: SSE, not WebSocket

`GET /api/events` streams `snapshot`, `session.started`, `session.extended`, `session.ended`, and a `ping` every 25s. A per-account hub keeps subscriber channels; publish is non-blocking (drop for slow clients, they resync on reconnect). EventSource handles reconnection natively, and the server sends a fresh snapshot on every connect, so missed events are self-healing. WebSocket was rejected as bidirectional capability with no use case; polling was rejected as either laggy or chatty.

### Frontend: vanilla ES modules, embedded

`ui/` contains `index.html`, `app.js`, `sw.js`, `manifest.webmanifest`, `styles.css`, and icons, embedded with `//go:embed`. No bundler, no node_modules. The service worker does two things: cache the shell network-first, and handle `push` / `notificationclick`. The page renders from the SSE snapshot and a 1s local tick. Audio requires a user gesture, so the audio context is primed on the first interaction and reused at session end; the end alert is a short chime plus `Notification` when permission exists.

Push subscription uses the VAPID public key from `/api/push/public-key`; the private key and subject come from env.

### Configuration surface

```
PUBLIC_URL                 required, absolute https URL
OIDC_ISSUER                required
OIDC_CLIENT_ID             required
OIDC_CLIENT_SECRET         required (secret)
OIDC_REDIRECT_URL          default ${PUBLIC_URL}/auth/callback
OIDC_ALLOWED_GROUP         optional
OIDC_ALLOWED_EMAILS        optional, comma-separated
SESSION_SECRET             required (secret)
TOKEN_ENCRYPTION_KEY       required (secret, base64 32 bytes)
TODOIST_CLIENT_ID          required
TODOIST_CLIENT_SECRET      required (secret)
TODOIST_REDIRECT_URL       default ${PUBLIC_URL}/todoist/callback
TODOIST_FILTER             default "today | overdue"
VAPID_PUBLIC_KEY           required
VAPID_PRIVATE_KEY          required (secret)
VAPID_SUBJECT              required, mailto: or https:
DEFAULT_DURATION           default 25m
MIN_DURATION / MAX_DURATION default 1m / 8h
LISTEN_ADDR                default :8080
DATA_DIR                   default /data
TZ                          default UTC, used for daily totals
```

Startup aggregates every missing or malformed value into one error listing names only. Discovery is attempted at startup and failure is fatal (the orchestrator restarts); this keeps request paths free of lazy-initialization races.

### Package layout and routes

```
cmd/focusd/main.go          wiring, startup, shutdown
internal/config             env parsing + validation
internal/store              sqlite, migrations, typed access
internal/auth               oidc, cookie sessions, middleware
internal/sessions           service, sweeper, SSE hub
internal/todoist            oauth, rest client, write-back worker
internal/push               vapid, sender, pruning
internal/httpapi            routes, handlers, embed of ui/
```

```
GET  /                          app shell (auth required)
GET  /auth/login|callback       OIDC
POST /auth/logout
GET  /api/state                 user, active session, connection status
GET  /api/events                SSE snapshot + transitions
POST /api/sessions              start (replace flag allowed)
POST /api/sessions/{id}/extend
POST /api/sessions/{id}/abandon
GET  /api/history               recent sessions + daily totals
GET  /api/tasks?q=              Todoist list/search
GET  /todoist/connect|callback
POST /todoist/disconnect
GET  /api/push/public-key
POST /api/push/subscribe
DELETE /api/push/subscribe
GET  /healthz                   unauthenticated readiness
```

### Container and release

Multi-stage build. The builder stage is pinned to `golang:1.24-alpine`; the final stage is `gcr.io/distroless/static-debian12:nonroot` (CA certificates included, no shell). `CGO_ENABLED=0` with `modernc.org/sqlite`, `-trimpath`, and `-ldflags "-s -w -X main.version=..."`. Buildx uses `--platform=$BUILDPLATFORM` and `TARGETOS/TARGETARCH` to cross-compile both architectures without QEMU.

CI: `gofmt -l`, `go vet`, `go test -race ./...`, `go build` on PRs and main. Release: `docker/metadata-action` derives tags, `build-push-action` pushes `linux/amd64,linux/arm64` to `ghcr.io/<owner>/focus-timer` using `GITHUB_TOKEN` with `packages: write`. Main publishes `:main`; `v*` tags publish `X.Y.Z`, `X.Y`, and `latest`, with `org.opencontainers.image.source`/`revision` labels.

## Risks / Trade-offs

- **Push on iOS requires an installed PWA and a permission gesture** → the UI detects the platform and shows install instructions; the spec still permits in-page sound as the fallback.
- **Cookie sessions cannot be revoked before expiry** → 7-day TTL, `HttpOnly`/`Secure`, logout clears the cookie; adding a session table is a contained future change.
- **Todoist write-back duplicates after ambiguous failures** → comment marker plus a pre-retry comment scan; worst case is a duplicate visible comment, never a lost record.
- **Sweeper tick granularity** → up to 2s late end and push; acceptable, and the DB conditional update prevents double transitions.
- **SQLite single writer** → WAL plus a 5s busy timeout; the workload is a handful of users and a few writes per session.
- **OIDC provider unavailable at startup** → fatal exit and orchestrator restart; self-healing, but the app is down until the provider returns.
- **Server clock accuracy** → all expiry math trusts the host clock; clusters normally run NTP, and the failure mode is early/late ends rather than corruption.
- **Public repository** → no secrets in the tree; configuration is env-only, and the Todoist app secret lives at deploy time.
- **Service worker staleness after upgrade** → network-first shell with a cache-busting build version, so a stale worker revalidates on next load.

## Migration Plan

Greenfield; no data migration. Deployment order for the first release: create the OIDC client and Todoist OAuth app, generate `SESSION_SECRET`, `TOKEN_ENCRYPTION_KEY`, and a VAPID key pair, deploy the image with a persistent volume at `DATA_DIR`, then point probes at `/healthz`. Rollback is redeploying the previous image tag; the schema is additive within a major version.

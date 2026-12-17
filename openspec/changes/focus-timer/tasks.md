# Tasks

## 1. Foundation

- [ ] 1.1 Initialize the Go module at the final repository path (for example `github.com/<owner>/focus-timer`) with a Go 1.24 toolchain and add `coreos/go-oidc/v3`, `golang.org/x/oauth2`, `modernc.org/sqlite`, and `webpush-go`; verify `go build ./...` succeeds with an empty `main`.
- [ ] 1.2 Create the package skeleton from `design.md` (`cmd/focusd`, `internal/config`, `internal/store`, `internal/auth`, `internal/sessions`, `internal/todoist`, `internal/push`, `internal/httpapi`, `ui/`) and a `main` that loads config, logs the build version, and exits; verify `go vet ./...` is clean.
- [ ] 1.3 Implement environment parsing and validation with defaults, aggregated errors that name every missing or malformed key, and no secret values in messages; verify table-driven tests cover defaults, missing required keys, bad durations/URLs, and bad base64 keys.
- [ ] 1.4 Add the logger and request-logging middleware with secret redaction; verify a test asserts a configured secret never appears in captured log output.

## 2. Store and token vault

- [ ] 2.1 Add embedded migration v1 creating `users`, `todoist_accounts`, `sessions`, `push_subscriptions`, and `schema_migrations`, including the partial unique index for one active session per user; verify migration applies to a fresh temp DB and reopening does not re-apply it.
- [ ] 2.2 Implement SQLite open with WAL, `busy_timeout`, `foreign_keys`, and a ping used by readiness; verify a test writes, closes, reopens, and reads the same data.
- [ ] 2.3 Add typed store methods: user upsert by (issuer, subject) with email update, session create/extend/finalize/list/history, subscription upsert/delete/list-by-user, and Todoist account save/load/mark-disconnected; verify tests cover unique-violation mapping for a second active session and cross-user query isolation.
- [ ] 2.4 Implement the AES-256-GCM token vault (version byte, per-record nonce) used only through get/set token methods; verify tests round-trip, reject a tampered ciphertext, and confirm the plaintext token is absent from a raw row dump.
- [ ] 2.5 Implement session finalization as a conditional update that also claims write-back state transitions exactly once; verify a concurrency test running two finalizers produces one outcome.

## 3. Authentication

- [ ] 3.1 Initialize the OIDC provider from the configured issuer with discovery at startup and a fatal startup error on failure; verify tests against an `httptest` discovery/JWKS server and a startup failure test.
- [ ] 3.2 Implement `/auth/login` that sets short-lived state, nonce, and PKCE cookies and redirects with the configured client id, redirect URI, and scopes; verify a handler test asserts every authorization parameter and cookie attribute.
- [ ] 3.3 Implement `/auth/callback` validating state, exchanging the code, verifying issuer/audience/nonce/signature, applying the optional group or email restriction, provisioning the account, and setting the signed session cookie; verify tests for success, state mismatch, invalid ID token, denied non-member, and email change resolving the same account.
- [ ] 3.4 Add session middleware, logout, and the same-origin check on non-GET requests; verify tests reject a cross-origin POST, an expired or tampered cookie, and confirm logout clears the cookie.
- [ ] 3.5 Implement RP-initiated logout redirect when the provider advertises an end-session endpoint; verify handler tests with and without that field in discovery.

## 4. Sessions and live state

- [ ] 4.1 Implement Start/Extend/Abandon with duration bounds, default duration, conflict response, explicit replacement (previous session abandoned), task title snapshot, and optional note; verify unit tests cover each scenario in `focus-sessions`, including 409 and replacement.
- [ ] 4.2 Implement the sweeper with a fake-clock-compatible now function, conditional finalize, and boot-time recovery of overdue sessions; verify tests finalize exactly once across overlapping ticks, recover an overdue session after simulated restart, and leave future sessions active.
- [ ] 4.3 Implement the per-account SSE hub and `/api/events` with snapshot on connect (including `server_now`), transition events, 25s pings, and slow-client drop; verify an `httptest` streaming test receives the snapshot then a start event and resynchronizes after reconnect.
- [ ] 4.4 Implement `/api/state`, `/api/history` with daily totals grouped by configured `TZ`, and JSON error responses; verify tests cover a day-boundary total, per-user isolation, and 404 for another user's session id.
- [ ] 4.5 Wire session handlers and document the route list in the README; verify handler tests require authentication on every session route.

## 5. Todoist

- [ ] 5.1 Implement `/todoist/connect` and `/todoist/callback` with state cookies, code exchange, and encrypted token storage for the authenticated account; verify fake-provider tests for success, state mismatch, provider error, and absence of the token from every response body.
- [ ] 5.2 Implement the Todoist REST client for the configured filter, free-text search, and duration mapping to seconds; verify fake-server tests cover default filter, search, and a task with no duration.
- [ ] 5.3 Implement connection status, `/todoist/disconnect`, and 401 handling that marks the account disconnected without touching local sessions; verify a fake-401 test and the status response shape.
- [ ] 5.4 Implement write-back: claim `pending` sessions, post the marker comment with focused/planned/note, scan existing comments before retrying an ambiguous failure, apply capped backoff, and stop on auth failure; verify fake-server tests cover success, transient retry, duplicate suppression, abandoned skip, and free-session skip.
- [ ] 5.5 Connect write-back to completed sessions in the sweeper and record attempts; verify a test that completes one session with a task results in exactly one comment request.

## 6. Notifications

- [ ] 6.1 Initialize VAPID keys from the environment, fail startup on an invalid key pair, and expose `/api/push/public-key`; verify startup tests and a handler test returning the configured public key.
- [ ] 6.2 Implement subscribe, idempotent re-subscribe by endpoint, unsubscribe, and per-account listing; verify tests cover duplicate endpoints, deletion, and isolation between accounts.
- [ ] 6.3 Implement push fan-out with a minimal payload, delivery to every subscription of the owning account, pruning on 404/410, and no indefinite retry; verify tests against fake push endpoints assert all devices targeted, a dead endpoint is removed, and another account's endpoint is untouched.
- [ ] 6.4 Send the end-of-session push from the completion path only for completed sessions; verify a fake-clock test observes a push at expiry and none on abandon.

## 7. Frontend PWA

- [ ] 7.1 Build the app shell and state rendering with a 1s tick derived from `server_now` and the active session's end instant; verify counting is correct after manually shifting the browser clock while the server stays authoritative.
- [ ] 7.2 Add start (task or manual title, duration, note), extend, abandon, and replace-confirmation controls; verify each action against a running server, including the 409 conflict path.
- [ ] 7.3 Build the task picker with the configured filter list, search box, and disconnected-state connect prompt; verify with both a connected and a disconnected account.
- [ ] 7.4 Implement the end alert: a primed audio chime and browser notification when permission is granted, with a visible ended state when it is not; verify with a 1-minute session in an open tab and again with permission denied.
- [ ] 7.5 Add the history view with recent sessions and daily totals; verify the rendered totals match `/api/history`.
- [ ] 7.6 Add the manifest, service worker (network-first shell, `push` and `notificationclick` handlers), and install guidance for iOS and Android; verify the app installs as a PWA and a push arrives with every tab closed.
- [ ] 7.7 Serve `ui/` through `//go:embed` with a build-version cache-busting query; verify the built binary serves the complete UI with no external asset files.

## 8. Container, CI, and documentation

- [ ] 8.1 Write the multi-stage `Dockerfile` (pinned builder, `CGO_ENABLED=0`, `TARGETOS/TARGETARCH` cross-compile, distroless nonroot, version ldflags); verify `podman build` succeeds locally and `podman inspect` shows the nonroot user with no shell in the final image.
- [ ] 8.2 Implement `/healthz` readiness from a DB ping and graceful shutdown that stops the sweeper, ends SSE streams, and closes the database; verify a manual SIGTERM during an active session leaves it active after restart and ends streams promptly.
- [ ] 8.3 Add `.github/workflows/ci.yml` running `gofmt -l`, `go vet`, `go test -race ./...`, and `go build` on pull requests and main; verify the same commands locally and validate the workflow with `actionlint`.
- [ ] 8.4 Add `.github/workflows/release.yml` using metadata-action tags and buildx to push amd64/arm64 images to `ghcr.io/<owner>/focus-timer` with `GITHUB_TOKEN`, `packages: write`, and source/revision labels; verify by pushing a pre-release tag and inspecting the multi-arch manifest with `docker buildx imagetools inspect`.
- [ ] 8.5 Write the README covering OIDC client setup, Todoist OAuth app setup, VAPID key generation, the complete environment table, local `podman run` commands, image tags, and the architecture summary; verify every documented command runs as written against a local container.

## 9. Integration verification

- [ ] 9.1 Add an end-to-end test wiring fake OIDC, Todoist, and push servers to the real handler stack, covering login, session start, sweeper completion, one write-back comment, and one push per subscribed device; verify it passes under `go test -race ./...`.
- [ ] 9.2 Run a manual acceptance pass of the installed PWA on a phone (push with the app closed, reconnect after revoking Todoist access, timer continuity across two devices); record the result in the change review.

## Workflow follow-up

- Archive this change after the project's review requirements are satisfied.
- Verify the archived specs and change contents after archiving.

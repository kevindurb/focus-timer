# Proposal

## Why

Focus time rarely survives contact with a browser tab: a countdown dies when the tab closes, and a session started on one device is invisible on the next. This change builds a small, self-hosted, multi-user focus timer in Go whose state lives on the server, so any signed-in device sees and controls the same session, and whose Todoist integration lets people timebox real tasks and record the result where the work already lives.

## What Changes

- New single-binary Go web application (server-rendered API + embedded PWA frontend) with a SQLite store.
- Multi-user authentication via a single generic OIDC provider configured from environment variables; no local passwords and no provider-specific code.
- Task timebox sessions: pick a task, choose a duration, start one session; the server owns the start time and end time so the session survives tab closure, device sleep, and process restarts.
- Todoist integration as a second OAuth flow: the operator registers one Todoist OAuth app, each user clicks "Connect to Todoist", and their token is stored encrypted per account.
- Todoist read (today/overdue task list plus search) and write-back (a comment recording focused duration on the task when a session ends).
- Live cross-device state via Server-Sent Events; all devices for a user follow the same session.
- End-of-session alerts through Web Push to installed PWAs, plus in-page sound and browser notification when a tab is open.
- Container-first packaging: a non-root, distroless image published as multi-arch (amd64/arm64) to GHCR by GitHub Actions, configured entirely through environment variables.
- **BREAKING**: none; this is a greenfield project.

## Capabilities

### New Capabilities

- `user-auth`: OIDC login, session cookies, per-user account provisioning, and optional group-based access restriction.
- `focus-sessions`: Task timebox session lifecycle (start, extend, end, abandon), server-authoritative expiry, per-user live state, and session history with daily totals.
- `todoist-integration`: Per-user Todoist OAuth connection, encrypted token storage, task reading, and session write-back.
- `notifications`: Web Push subscriptions, end-of-session push fan-out, and in-page sound/browser notification behaviour.
- `container-release`: Reproducible container image and CI/release pipeline that publishes versioned multi-arch images to GHCR.

### Modified Capabilities

- None; the project has no existing specs.

## Impact

- New code and repository layout: `cmd/`, `internal/`, `ui/`, `Dockerfile`, `.github/workflows/`.
- External services at runtime: one OIDC provider (discovery + authorization code flow) and the Todoist API (OAuth + REST), plus browser push services.
- New persistent state in SQLite under `/data`: users, Todoist accounts, sessions, push subscriptions.
- Required environment configuration for the OIDC client, Todoist OAuth app, token encryption key, VAPID keys, and public URL.
- No existing code, APIs, or users are affected.

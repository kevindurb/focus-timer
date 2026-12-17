# Proposal

## Why

After a user connects Todoist successfully, the task picker is empty and `GET /api/tasks` returns 502 because the client still speaks the pre-v1 Todoist REST shape: it calls `/api/v1/tasks?filter=…` and decodes the response as a bare array, while API v1 only filters through `/api/v1/tasks/filter?query=…` and wraps every list in a cursor-paginated `{"results": […], "next_cursor": …}` envelope. The same array decode in the write-back comment lookup will fail once a timeboxed session completes, so both the read and write paths are broken against the live API.

## What Changes

- List tasks through `GET /api/v1/tasks/filter?query=<filter>&limit=<n>` for both the configured default filter (`TODOIST_FILTER`, default `today | overdue`) and free-text search (`search: <q>`).
- Decode the `{"results": [...], "next_cursor": ...}` envelope, following `next_cursor` until it is null, with a bounded page cap so a misbehaving upstream cannot loop forever or exhaust memory.
- Apply the same envelope handling to the comment lookup used for idempotent write-back, and audit the remaining v1 calls for the same array assumption.
- Return an empty task list (not an error) when a page legitimately has no results.
- Replace the bare-array test fixtures with paginated fixtures covering a null cursor, a second page, and the page cap; update the HTTP-level fake Todoist server that still answers with a bare array.

No user-facing API, database schema, or configuration change: `GET /api/tasks` keeps its current response shape and `TODOIST_FILTER` keeps its meaning.

## Capabilities

### New Capabilities

- None.

### Modified Capabilities

- `todoist-integration`: task listing must return every matching task the provider reports across paginated responses, and comment lookup used for duplicate suppression must read the same paginated comment list. Both requirements are currently defined in the in-progress `focus-timer` change because the project has no archived specs; the delta targets that capability path.

## Impact

- Code: `internal/todoist/service.go` (`Tasks`, `hasMarkerComment`, request/response helpers).
- Tests: `internal/todoist/service_test.go` and `internal/httpapi/main_test.go` fake Todoist servers/fixtures.
- External API: Todoist REST v1 (`/api/v1/tasks/filter`, `/api/v1/comments`, pagination cursors).
- No migrations, no new dependencies, no breaking changes for clients.

# Design

## Context

See `proposal.md` for motivation and `specs/todoist-integration/spec.md` for the behavior contract.

The current client is a single `Service` in `internal/todoist/service.go` that issues authenticated JSON requests through `doJSONWithToken`:
`Tasks` builds `/api/v1/tasks?filter=…` and decodes a bare `[]Task`; `hasMarkerComment` builds `/api/v1/comments?task_id=…` and decodes a bare `[]struct{Content}`. Both calls assume the pre-v1 response shape. Tests use hand-written `httptest` fakes (`internal/todoist/service_test.go`, `internal/httpapi/main_test.go`) that also emit bare arrays, so the regression is invisible to the suite.

Todoist API v1 constraints from the provider docs:

- Filtering is `GET /api/v1/tasks/filter?query=<filter>` (required `query`, max 1024 chars). `GET /api/v1/tasks` accepts only project/section/parent/label/ids narrowing and has no `filter` or `search` parameter.
- Every list endpoint returns `{"results": [...], "next_cursor": "…"|null}`.
- `limit` defaults to 50 and is capped at 200; the next page is requested with `cursor=<next_cursor>` and identical other parameters.

The app is Go 1.24, so generics are available. There are no database or public API changes.

## Goals / Non-Goals

**Goals:**

- One code path for the default filter and free-text search (`search: <q>` is itself a Todoist filter expression).
- Every list read goes through one pagination helper, so a future list endpoint cannot reintroduce the array-decode bug.
- Pagination terminates deterministically even against a misbehaving upstream.
- Tests fail if the client regresses to bare-array decoding.

**Non-Goals:**

- Caching, incremental sync, or storing Todoist task state locally.
- Changing the `/api/tasks` response shape, `TODOIST_FILTER` semantics, or the task picker UI.
- Retry/backoff behavior for write-back (unchanged).
- Validating the length of an operator-supplied filter.

## Decisions

### Filter endpoint for both list modes

`Tasks` chooses the query string exactly as today — `TODOIST_FILTER` or `search: <q>` — but sends it to `/api/v1/tasks/filter` as `query`. One endpoint covers both modes and matches the provider's documented filter grammar.

Alternative rejected: keep `/api/v1/tasks` and translate the filter into supported parameters. Todoist filters are boolean expressions (`today | overdue`), so only the filter endpoint can evaluate them.

### Generic paginated envelope and a bounded page walk

Introduce a generic envelope in the package:

```go
type paginated[T any] struct {
    Results    []T     `json:"results"`
    NextCursor *string `json:"next_cursor"`
}
```

A helper (`getAllPages[T]`) appends page results, stops when `NextCursor` is nil or empty, and refuses to issue more than `maxPages` requests. Requests use `limit=200` (the provider maximum) and pass the cursor back unchanged with the same query/cursor-excluded parameters, as required. When the cap is reached the helper returns the pages already collected and logs a warning that the list was truncated; it does not fail the request. With 20 pages this bounds a listing at 4,000 tasks, far beyond a usable picker, while guaranteeing termination.

Alternatives considered:
- **No cap, follow until null** — a bug in the provider (or a cursor that never terminates) would hang a request and grow memory without bound. Rejected.
- **Fail on cap** — turns a large-but-valid account into a 502; truncation with a warning is the lesser failure. Rejected.
- **Decode each page into `[]Task` with a custom `UnmarshalJSON`** — hides the envelope in the model type and does not help the comments endpoint. Rejected.

`Tasks` returns an empty, non-nil slice when no page has results, so the handler keeps emitting `"tasks": []`.

### Comments use the same helper, with early exit

`hasMarkerComment` requests `/api/v1/comments?task_id=…&limit=200` and scans pages for the marker, stopping as soon as it is found (or at the same page cap). This preserves duplicate suppression without reading a full comment history when the marker is on page one.

### Refactor request/decode so pagination reuses auth and error handling

Split `doJSONWithToken` into the HTTP-plus-decode primitive it already is and a thin page walker that calls it per page. That keeps a single place that sets the bearer token, maps 401/403 to `ErrDisconnected`, maps non-2xx to `ErrProvider`, and wraps decode errors, so pagination cannot bypass those rules. An auth rejection on any page disconnects the account and aborts the walk.

## Risks / Trade-offs

- **Truncation at the page cap hides tasks** → cap is high (4,000) and hitting it logs a warning; the picker still works with the tasks returned.
- **Filter longer than 1024 chars is rejected by the provider** → unchanged from today and only reachable through operator configuration; a 400 still surfaces as `ErrProvider`/502 without exposing the query.
- **Fake servers currently answer `/api/v1/tasks`** → update both fakes to serve `/api/v1/tasks/filter` and envelope fixtures, so an un-migrated client fails the tests.
- **Delta targets a capability that only exists in the unarchived `focus-timer` change** → archive `focus-timer` before this change; otherwise archive reports that the target spec does not exist and only ADDED deltas are allowed.

## Migration Plan

Ship in the next image; no schema or config migration. Rollback is reverting the image tag (the old client fails against v1, so rollback restores the reported bug, not a working state). Verify after deploy: `GET /api/tasks` returns `200` with tasks for an account whose filter matches more than 50 tasks, free-text search narrows the list, and a completed session posts exactly one marker comment.

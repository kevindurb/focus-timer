# Tasks

## 1. Pagination primitive

- [x] 1.1 Add the generic `paginated[T]` envelope (`results`, `next_cursor`) and a page-walk helper that sets `limit=200`, passes the cursor back unchanged, stops on a null/empty cursor, and stops at `maxPages`; verify with a unit test whose fixture returns three pages and a null cursor, asserting every item is returned in order.
- [x] 1.2 Add a test where every page returns a non-null cursor, asserting the helper issues exactly `maxPages` requests, returns the accumulated results, and logs the truncation warning rather than failing.
- [x] 1.3 Add a test where a later page returns 401, asserting the walk aborts with `ErrDisconnected` and the account is marked disconnected without returning partial results.

## 2. Task listing

- [x] 2.1 Change `Tasks` to request `/api/v1/tasks/filter` with `query=<filter or "search: <q>">` and walk all pages; verify the service test asserts the request path and `query` value for both the default filter and a search term, and asserts `duration` still converts to seconds.
- [x] 2.2 Update the Todoist fake in `internal/todoist/service_test.go` to answer `/api/v1/tasks/filter` with the paginated envelope (cursor echoed from `cursor`); verify the default-filter, search, duration, and auth-rejection tests pass.
- [x] 2.3 Add a two-page task fixture (non-null cursor then null) and an empty-results fixture; verify the first returns tasks from both pages and the second returns a non-nil empty slice with no error.

## 3. Comment lookup for write-back

- [x] 3.1 Change `hasMarkerComment` to page through `/api/v1/comments?task_id=…` using the same helper and stop as soon as the marker is found; verify the existing duplicate-suppression test passes against an envelope-shaped fake and no second comment is posted.
- [x] 3.2 Add a test where the marker comment is on the second page, asserting the marker is found, the comment is not re-posted, and two comment pages were requested.
- [x] 3.3 Add a test where the marker is on the first page and that page still carries a non-null cursor, asserting the lookup stops after one request.

## 4. HTTP layer

- [x] 4.1 Update the Todoist fake in `internal/httpapi/main_test.go` to serve `/api/v1/tasks/filter` and the paginated envelope; verify the existing task-picker integration tests pass.
- [x] 4.2 Add an integration test that `GET /api/tasks` returns `200`, `connected: true`, and tasks from more than one provider page; verify with `go test ./internal/httpapi`.

## 5. Verification

- [x] 5.1 Run `gofmt -l .`, `go vet ./...`, and `go test ./...` and confirm all are clean.
- [x] 5.2 Search the package for remaining list requests and bare-slice decodes (`grep -n "api/v1" internal/todoist internal/httpapi`) and confirm every v1 list read goes through the paginated helper.

## Workflow follow-up

- Archive the `focus-timer` change before this one so the `todoist-integration` target spec exists; otherwise archive refuses the MODIFIED delta.
- After the image is published, confirm on the deployed instance that `/api/tasks` returns tasks for an account with more than 50 matches, free-text search narrows the list, and a completed session leaves exactly one marker comment.

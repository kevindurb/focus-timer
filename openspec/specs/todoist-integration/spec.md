# todoist-integration Specification

## Purpose

Let each user connect their own Todoist account, pick real tasks to timebox, and record finished focus time back on those tasks without exposing credentials to clients.

## Requirements

### Requirement: Each user connects Todoist through OAuth
The system SHALL connect a user's Todoist account using the authorization-code flow of a single operator-registered Todoist OAuth application, with client credentials supplied by environment configuration.

#### Scenario: Connect flow completes
- **WHEN** a user starts the connect flow and authorizes the application at Todoist with a matching state value
- **THEN** the system exchanges the code for an access token and marks the account connected

#### Scenario: State mismatch aborts the connection
- **WHEN** the Todoist callback arrives with a missing or mismatched state value
- **THEN** the system rejects it without storing any credential

#### Scenario: User declines authorization
- **WHEN** the provider redirects back with an error instead of an authorization code
- **THEN** the system leaves the account disconnected and reports that the connection was not completed

### Requirement: Todoist credentials are stored encrypted and never exposed
The system SHALL store each account's Todoist token encrypted at rest and SHALL never return it to a client, log it, or include it in error output.

#### Scenario: Token is absent from client payloads
- **WHEN** a client requests connection status or any account data
- **THEN** the response indicates connected or disconnected without including the token or its ciphertext

#### Scenario: Stored token is unreadable at rest
- **WHEN** the database is inspected without the configured encryption key
- **THEN** the stored Todoist token is not present in plaintext

### Requirement: Revoked credentials degrade to disconnected
The system SHALL treat an authentication rejection from Todoist as a lost connection, SHALL preserve the user's local sessions, and SHALL allow the user to reconnect.

#### Scenario: Rejected token disconnects the account
- **WHEN** Todoist rejects a request with an authentication error
- **THEN** the account is marked disconnected, further Todoist calls for it stop until reconnected, and the timer keeps working locally

#### Scenario: Reconnect restores task features
- **WHEN** a disconnected user completes the connect flow again
- **THEN** task listing and write-back resume with the new token

### Requirement: Users can list Todoist tasks to timebox
While connected, the system SHALL expose the user's open tasks using a configurable filter that defaults to today and overdue, plus free-text search, including any planned duration recorded on the task, and SHALL return every matching task the provider reports across its paginated result pages.

#### Scenario: Default list shows today and overdue
- **WHEN** a connected user opens the task picker without a search term
- **THEN** the system returns open tasks matching the configured filter, with titles and durations where present

#### Scenario: Search narrows the list
- **WHEN** a connected user submits a search term
- **THEN** the system returns matching open tasks from that user's Todoist account only

#### Scenario: Matching tasks span multiple provider pages
- **WHEN** the provider returns matching tasks across more than one page of results
- **THEN** the system returns the tasks from every page it retrieves, not just the first page

#### Scenario: No matching tasks is not a failure
- **WHEN** the provider reports an empty result set for the filter or search
- **THEN** the system returns an empty task list rather than an error

#### Scenario: Disconnected user sees a connect prompt
- **WHEN** a user without a Todoist connection opens the task picker
- **THEN** the system offers to connect Todoist instead of failing

### Requirement: Sessions snapshot their task
The system SHALL record the Todoist task identity and a title snapshot on the session so that later task edits or deletions do not corrupt session history.

#### Scenario: Renamed task keeps session readable
- **WHEN** a task is renamed or deleted in Todoist after a session used it
- **THEN** the existing session still displays the title captured at start time

### Requirement: Completed sessions are written back as a comment
When a connected user's session completes, the system SHALL add a comment to the session's Todoist task recording actual focused time, planned time, and an optional user note, SHALL retry failures without blocking the timer, and SHALL suppress duplicates by checking every page of the task's existing comments.

#### Scenario: Comment is added on completion
- **WHEN** a session with a Todoist task completes while the account is connected
- **THEN** a comment on that task states the focused duration and the planned duration

#### Scenario: Write-back failure is retried
- **WHEN** the comment request fails with a transient error
- **THEN** the system retries later while the session remains recorded locally, and does not duplicate the comment on success

#### Scenario: Duplicate check spans every comment page
- **WHEN** a retried write-back inspects the task's existing comments and the marker comment is on a page other than the first
- **THEN** the system finds it across the retrieved pages and does not post a second comment

#### Scenario: Abandoned session is not written back
- **WHEN** a session is abandoned before its end instant
- **THEN** no Todoist comment is added for it

#### Scenario: Free sessions skip write-back
- **WHEN** a session completes without a Todoist task
- **THEN** no Todoist request is made for it

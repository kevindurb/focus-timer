# Spec Delta

## MODIFIED Requirements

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

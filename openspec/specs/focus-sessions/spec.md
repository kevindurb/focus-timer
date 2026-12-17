# focus-sessions Specification

## Purpose

Run task timebox sessions owned by the server so that one focus session stays accurate and controllable from every device a user signs in on.

## Requirements

### Requirement: A session is started with a task or free title and a duration
The system SHALL start a session from an optional Todoist task reference or a manual title, with a duration that defaults from configuration and may be overridden within configured minimum and maximum bounds.

#### Scenario: Starting from a task
- **WHEN** a user starts a session with a Todoist task and an accepted duration
- **THEN** the system creates an active session recording the task reference, a title snapshot, the start time, and the planned duration

#### Scenario: Duration outside bounds is rejected
- **WHEN** a requested duration is below the minimum or above the maximum
- **THEN** the system rejects the request and leaves any existing state unchanged

#### Scenario: Session without a task is allowed
- **WHEN** a user starts a session with only a manual title or no title
- **THEN** the system creates the session without requiring a Todoist connection

### Requirement: Only one session is active per account
The system SHALL allow at most one active session per account and SHALL reject a second start with a conflict response unless the client explicitly asks to replace the active session.

#### Scenario: Second start conflicts
- **WHEN** a user with an active session starts another session without requesting replacement
- **THEN** the system responds with a conflict and preserves the original session

#### Scenario: Replacement abandons the previous session
- **WHEN** a user requests replacement while a session is active
- **THEN** the previous session is closed as abandoned at that moment and the new session becomes active

### Requirement: Expiry is decided by the server
The system SHALL compute the session end as start time plus planned duration on the server, SHALL finalize a session once that instant passes even if no client is connected, and SHALL recover correctly from process restarts.

#### Scenario: Expiry occurs with no client connected
- **WHEN** an active session's end instant passes while all clients are closed
- **THEN** the server finalizes it as completed and records its actual end time

#### Scenario: Restart finalizes overdue sessions
- **WHEN** the process restarts and finds a session whose end instant has already passed
- **THEN** the session is finalized on recovery without requiring a client request

#### Scenario: Early finalization does not occur
- **WHEN** a session's end instant has not yet passed
- **THEN** the server keeps it active and reports the remaining time derived from server time

### Requirement: Clients converge on the same live state
The system SHALL push session state changes to all connected devices of the account and SHALL include server time so clients compute remaining time without trusting their own clocks.

#### Scenario: Second device follows the session
- **WHEN** a user opens a second device while a session is active
- **THEN** that device receives the current session, its end instant, and server time, and displays the same remaining time as the other device

#### Scenario: Reconnect resynchronizes
- **WHEN** a device's live connection drops and later reconnects
- **THEN** it receives the current authoritative state rather than relying on missed events

### Requirement: A session can be extended or abandoned
The system SHALL allow the owner to extend an active session by additional time or to abandon it before its end instant, recording the outcome and the actual elapsed duration.

#### Scenario: Extension moves the end instant
- **WHEN** the owner extends an active session by an accepted amount
- **THEN** the end instant increases by that amount and all connected devices observe the new remaining time

#### Scenario: Abandon closes early
- **WHEN** the owner abandons an active session
- **THEN** the session is finalized as abandoned with the elapsed time up to that moment

#### Scenario: Extending a finished session fails
- **WHEN** the owner attempts to extend a session that is no longer active
- **THEN** the system rejects the request and reports that the session has ended

### Requirement: Owners can review session history and daily totals
The system SHALL provide the owner with a reverse-chronological list of their sessions and a per-day total of completed focus time.

#### Scenario: History lists only the owner's sessions
- **WHEN** a user opens history
- **THEN** the system returns only that account's sessions, newest first, with task title, planned duration, actual duration, and outcome

#### Scenario: Daily total accumulates completed time
- **WHEN** multiple completed sessions exist on the same calendar day in the server's configured time zone
- **THEN** the reported daily total equals the sum of their actual durations

### Requirement: Session state is durable
The system SHALL persist sessions and their outcomes so that active and finished sessions survive process restarts and are never lost on shutdown.

#### Scenario: Shutdown does not lose the active session
- **WHEN** the process receives a termination signal while a session is active
- **THEN** the session remains stored and is reported as active after restart with the same start and end instants

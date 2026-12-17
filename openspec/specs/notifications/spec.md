# notifications Specification

## Purpose

Alert a user when a focus session ends, even when no application window is open, by pushing to each of their subscribed devices and by alerting open tabs locally.

## Requirements

### Requirement: Devices can subscribe to push notifications
The system SHALL accept a browser Web Push subscription from a signed-in user's device, associated with that account, and SHALL expose the public VAPID key needed to create it.

#### Scenario: Subscription is stored per device
- **WHEN** a signed-in user grants notification permission and the browser supplies a subscription
- **THEN** the system stores it for that account and device and confirms the device is subscribed

#### Scenario: Repeated subscription does not duplicate
- **WHEN** the same device subscribes again with the same endpoint
- **THEN** the system keeps one subscription for that account and endpoint

#### Scenario: Disabled subscription is removed
- **WHEN** a user disables notifications for a device
- **THEN** the system deletes that device's subscription and sends it no further pushes

### Requirement: Session end is pushed to all subscribed devices
When a session is finalized as completed, the system SHALL send a push notification to every subscription of the owning account, containing enough context to identify the task and duration.

#### Scenario: All devices receive the alert
- **WHEN** a session completes for an account with three subscribed devices
- **THEN** the system attempts a push to each of the three subscriptions

#### Scenario: Push is not sent for other accounts
- **WHEN** a session completes for one account
- **THEN** no subscriptions belonging to another account are used

#### Scenario: Abandoned session sends no push
- **WHEN** a session is abandoned before its end instant
- **THEN** no end-of-session push is sent

### Requirement: Dead subscriptions are pruned
The system SHALL delete a stored subscription when the push service reports it as gone or invalid, without affecting the account's other subscriptions.

#### Scenario: Expired endpoint is removed
- **WHEN** a push service responds that an endpoint is no longer valid
- **THEN** the system removes that subscription and continues delivering to the remaining devices

### Requirement: A push failure does not affect the session
The system SHALL record the session outcome regardless of push delivery results and SHALL NOT fail the session or block the sweeper because a push cannot be delivered.

#### Scenario: Push outage still finalizes the session
- **WHEN** the push service is unreachable as a session ends
- **THEN** the session is still finalized and recorded, and the failure is logged without retrying indefinitely

### Requirement: Open tabs alert locally
While a client has the application open, the system SHALL produce an audible cue and a browser notification at session end, in addition to any pushed notification.

#### Scenario: Open tab plays a sound and notifies
- **WHEN** a session ends while a tab is open and has notification permission
- **THEN** the tab plays an audible cue and shows a browser notification naming the finished task

#### Scenario: Open tab without permission still signals
- **WHEN** a session ends while a tab is open but notification permission is denied
- **THEN** the tab still plays the audible cue and updates the visible state to ended

### Requirement: Notification content stays minimal and private
The system SHALL include only the task title, duration, and a link to the application in a push payload, and SHALL NOT include Todoist tokens or other account secrets.

#### Scenario: Payload contains no secrets
- **WHEN** a push notification is constructed
- **THEN** its payload contains no access token, cookie value, or encryption material

# user-auth Specification

## Purpose

Authenticate every user through one external OIDC provider configured at runtime, and provision a private account per person without storing any passwords locally.

## Requirements

### Requirement: Login is delegated to a single OIDC provider
The system SHALL authenticate users only through the configured OIDC issuer, discovering its endpoints from the issuer's well-known document, and SHALL NOT offer local password authentication.

#### Scenario: Unauthenticated request is redirected
- **WHEN** an unauthenticated browser requests the application root or any protected page
- **THEN** the system redirects it to the provider's authorization endpoint with the configured client id, redirect URI, scopes, state, nonce, and a PKCE challenge

#### Scenario: Provider endpoints are discovered at runtime
- **WHEN** the system starts with a valid issuer URL
- **THEN** authorization, token, and JWKS endpoints are resolved from OIDC discovery rather than hard-coded provider URLs

### Requirement: Callback validates the authorization response
The system SHALL reject an authorization callback unless the returned state matches the pending login attempt, the code exchange succeeds, and the ID token's issuer, audience, nonce, and signature validate.

#### Scenario: Forged or replayed callback is rejected
- **WHEN** a callback arrives with a missing, unknown, or already-used state value
- **THEN** the system rejects the request without creating a session or account

#### Scenario: Invalid ID token is rejected
- **WHEN** the token response contains an ID token that fails issuer, audience, nonce, or signature validation
- **THEN** the system rejects the login and returns an authentication error

### Requirement: Accounts are keyed by issuer and subject
The system SHALL create or resolve a local account using the pair (issuer, subject) from the validated ID token, and SHALL treat the email address as display data that may change without creating a new account.

#### Scenario: First login provisions an account
- **WHEN** a user completes login with a previously unseen (issuer, subject)
- **THEN** the system creates exactly one account for that pair and establishes an authenticated session

#### Scenario: Email change preserves the account
- **WHEN** a returning user logs in with the same (issuer, subject) but a different email address
- **THEN** the system resolves the existing account, updates the display email, and keeps the user's sessions, connections, and subscriptions attached

### Requirement: Access can be restricted to an identity group
When an allowed group or allowed email list is configured, the system SHALL admit only users whose ID token satisfies that restriction and SHALL deny all others after successful authentication.

#### Scenario: Member of the allowed group is admitted
- **WHEN** a user authenticates and their configured group claim contains the allowed group
- **THEN** the system establishes the session

#### Scenario: Authenticated non-member is denied
- **WHEN** a user authenticates successfully but does not satisfy the configured group or email restriction
- **THEN** the system refuses to create a session and reports that access is not permitted

### Requirement: Authenticated sessions use protected cookies
The system SHALL represent authentication with an HTTP-only, Secure, SameSite=Lax cookie carrying an integrity-protected session value, and SHALL reject state-changing requests that are not same-origin.

#### Scenario: Cross-origin mutation is rejected
- **WHEN** a state-changing request arrives with a foreign Origin or Sec-Fetch-Site value
- **THEN** the system rejects it without modifying state

#### Scenario: Missing or invalid cookie requires login
- **WHEN** a protected request carries no cookie, an expired cookie, or a cookie whose integrity check fails
- **THEN** the system treats the request as unauthenticated and initiates login

### Requirement: Logout ends the local session
The system SHALL provide a logout action that clears the authentication cookie and, when the provider advertises an end-session endpoint, redirects the browser to it.

#### Scenario: Logout clears access
- **WHEN** a signed-in user triggers logout
- **THEN** the session cookie is cleared and subsequent protected requests require a new login

### Requirement: All user data access is scoped to the authenticated account
The system SHALL read and write sessions, Todoist connections, and notification subscriptions only for the authenticated account, and SHALL never expose one account's data or credentials to another.

#### Scenario: Another account's resource is inaccessible
- **WHEN** an authenticated user requests a session, connection, or subscription belonging to a different account
- **THEN** the system responds as if the resource does not exist and discloses nothing about it

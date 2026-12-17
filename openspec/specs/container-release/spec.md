# container-release Specification

## Purpose

Ship the application as a small, non-root, multi-architecture container image that is built, tested, and published automatically so operators can deploy a tagged release without building locally.

## Requirements

### Requirement: The application is delivered as one container image
The build SHALL produce a single container image that runs the Go server and its embedded frontend as a non-root user, contains no shell, and includes the CA certificates needed for outbound TLS.

#### Scenario: Image runs as non-root
- **WHEN** the image is started without a user override
- **THEN** the process runs as an unprivileged user and the container needs no writable layer except its data volume

#### Scenario: Outbound TLS works without extra packages
- **WHEN** the running container performs OIDC discovery, Todoist calls, or push delivery
- **THEN** those HTTPS requests succeed using certificates already present in the image

### Requirement: All configuration comes from the environment
The system SHALL read every deployment setting from environment variables, SHALL validate required settings during startup, and SHALL exit non-zero with an actionable message when a required setting is missing or malformed.

#### Scenario: Missing configuration fails fast
- **WHEN** the container starts without a required setting such as the OIDC issuer or client credentials
- **THEN** it exits non-zero and names the missing setting without printing secret values

#### Scenario: Secrets are not written to logs
- **WHEN** the application logs startup progress or errors
- **THEN** no client secret, Todoist token, encryption key, or VAPID private key appears in the output

### Requirement: The runtime contract is fixed
The system SHALL listen on a configurable HTTP port defaulting to 8080, SHALL store all persistent state under a configurable data directory defaulting to /data, and SHALL expose an unauthenticated health endpoint.

#### Scenario: Health endpoint reports readiness
- **WHEN** the process is running and its database is reachable
- **THEN** the health endpoint responds successfully without requiring authentication

#### Scenario: Unhealthy database is reported
- **WHEN** the database cannot be opened or queried
- **THEN** the health endpoint reports failure so orchestration does not route traffic to the instance

#### Scenario: Persistent state stays under the data directory
- **WHEN** sessions, accounts, tokens, and subscriptions are written
- **THEN** they reside in the configured data directory and survive container replacement when that directory is mounted

### Requirement: Shutdown is graceful
On a termination signal, the system SHALL stop accepting new requests, finish or release in-flight work, close live event streams, close the database cleanly, and leave active sessions active for the next start.

#### Scenario: Termination preserves an active session
- **WHEN** the container receives SIGTERM during an active session
- **THEN** it shuts down within the orchestration grace period and the session is still active after restart

#### Scenario: Live streams are closed
- **WHEN** shutdown begins
- **THEN** connected event streams receive an end-of-stream signal instead of hanging

### Requirement: Continuous integration checks every change
The project SHALL run formatting/vet, unit tests, and a build for every pull request and push to the main branch, and SHALL fail the check when any of them fails.

#### Scenario: Failing tests block the build
- **WHEN** a pull request introduces a failing test or a build error
- **THEN** the CI workflow reports failure

#### Scenario: A clean change passes
- **WHEN** a change vets cleanly, passes tests, and builds
- **THEN** the CI workflow reports success

### Requirement: Tagged releases publish multi-arch images to GHCR
On a version tag, the release workflow SHALL build linux/amd64 and linux/arm64 images and push them to the public GitHub Container Registry with semantic-version tags, a latest tag, and source/revision labels, authenticated by the workflow token rather than stored credentials.

#### Scenario: Version tag produces both architectures
- **WHEN** a tag such as v1.2.3 is pushed
- **THEN** the registry receives a multi-arch image addressable as 1.2.3, 1.2, and latest for amd64 and arm64

#### Scenario: Main branch publishes a moving tag
- **WHEN** a commit lands on the main branch
- **THEN** the workflow publishes an image tagged for that branch without altering released version tags

#### Scenario: No long-lived registry credentials are required
- **WHEN** the release workflow pushes an image
- **THEN** it authenticates with the repository's workflow token and requires no manually stored registry password

### Requirement: Builds are reproducible from the repository
The image SHALL be buildable from a clean checkout using only the repository contents, a pinned Go toolchain version, and committed dependency checksums, without CGO or host-specific steps.

#### Scenario: Clean checkout builds
- **WHEN** a developer builds the image from a fresh clone with no local artifacts
- **THEN** the build completes using only committed files and pinned dependency versions

#### Scenario: No hidden host dependencies
- **WHEN** the image is built on a different machine or architecture-matched runner
- **THEN** the result behaves the same because the binary is static and CGO is disabled

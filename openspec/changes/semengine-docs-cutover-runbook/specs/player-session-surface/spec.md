## MODIFIED Requirements

### Requirement: A bounded same-origin bridge protects the upstream player credential
Same-origin HTTPS login SHALL verify a separate creator credential (never the upstream Bearer)
and mint a bounded `HttpOnly`/`Secure`/`SameSite=Strict` session mapped immutably to one fixed
upstream endpoint, Bearer, player, and world scope. An adapter-node server SHALL own raw
WebSocket upgrades, enforce exact `Host`/`Origin`/CSRF checks, relay text-only `player/v1`
payloads within 262,144 bytes with no game logic, and NOT defer this bridge as a `SemEngine`
substrate ask.

#### Scenario: Browser authentication never exposes the Bearer
- **WHEN** a valid creator opens the same-origin player socket
- **THEN** the opaque server session selects the immutable upstream credential and scope, while no
  browser request, response, cookie readable by script, or application log contains the Bearer

#### Scenario: Creator authentication is independent of the upstream Bearer
- **WHEN** bootstrap/login receives a missing or invalid creator credential, including the upstream
  player Bearer
- **THEN** it returns the same authentication refusal, creates no session, and causes no upstream
  WebSocket or graph dial

#### Scenario: Valid creator authentication mints one bounded session
- **WHEN** bootstrap/login receives the separately configured valid creator credential with its
  exact same-origin Host, Origin, and CSRF proof
- **THEN** it mints or rotates one opaque bounded-lifetime session without exposing either
  credential to browser-readable state

#### Scenario: Session lifecycle invalidates old authority
- **WHEN** a session expires, the creator logs out, or successful authentication rotates it
- **THEN** the expired, logged-out, or prior session is refused for HTTP projection and WebSocket
  upgrade requests and cannot cause an upstream dial

#### Scenario: Upgrade authority is exact and fail-closed
- **WHEN** the upgrade has a missing or mismatched session, Host, Origin, CSRF proof, deployment
  mapping, or fixed upstream endpoint
- **THEN** the server refuses the upgrade before opening an upstream socket

#### Scenario: The bridge preserves the player protocol
- **WHEN** a bounded valid text message crosses either direction of an established bridge
- **THEN** the other socket receives the same complete `player/v1` payload bytes, while hop-local
  framing terminates independently and the bridge creates no protocol document, replay, sequence,
  or correlation decision

#### Scenario: The pinned message payload bound is explicit
- **WHEN** the current protocol version carries prose within its bounded 16 KiB envelope
- **THEN** the bridge applies its 262,144-byte complete WebSocket message payload bound on the
  upstream hop, and any protocol expansion that would exceed the reviewed envelope requires a
  deliberate bound review

#### Scenario: Resource limits close abusive or dead sockets
- **WHEN** a client sends a binary or oversized message, exceeds a socket/buffer bound, ignores
  backpressure, or fails the liveness contract
- **THEN** the bridge closes the affected connection within its bounded policy without exposing the
  Bearer or degrading other sessions into unbounded buffering

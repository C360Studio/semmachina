## MODIFIED Requirements

### Requirement: A bounded same-origin bridge protects the upstream player credential
Same-origin HTTPS login SHALL verify a separate creator credential (never the upstream Bearer;
config SHALL fail closed if absent or aliasing that Bearer) and mint a bounded
`HttpOnly`/`Secure`/`SameSite=Strict` opaque session mapped immutably to one fixed upstream
endpoint, Bearer, player, and world scope. An adapter-node custom Node server SHALL own raw
WebSocket upgrades, relay text-only `player/v1` payloads unchanged, and NOT defer this bridge as a
`SemEngine` substrate ask.

#### Scenario: Browser authentication never exposes the Bearer
- **WHEN** a valid creator opens the same-origin player socket
- **THEN** the opaque server session selects the immutable upstream endpoint, Bearer credential,
  player identity, and graph/world scope, while the Bearer is never sent to browser code, placed in
  a browser-readable cookie, accepted from browser input, or written to application logs

#### Scenario: Creator authentication is independent of the upstream Bearer
- **WHEN** bootstrap/login receives a missing or invalid creator credential, including the upstream
  player Bearer, or startup configuration omits the creator credential or aliases the upstream
  player Bearer
- **THEN** configuration fails closed at startup, and missing or invalid creator authentication
  returns one indistinguishable refusal, mints no session, and causes no upstream WebSocket or graph
  dial

#### Scenario: Valid creator authentication mints one bounded session
- **WHEN** bootstrap/login receives the separately configured valid creator credential with its
  exact same-origin Host, Origin, and CSRF proof
- **THEN** it mints or rotates one bounded-lifetime opaque server session cookie with `HttpOnly`,
  `Secure`, and `SameSite=Strict` without exposing either credential to browser-readable state

#### Scenario: Session lifecycle invalidates old authority
- **WHEN** a session expires, the creator logs out, or successful authentication rotates it
- **THEN** rotation invalidates the prior session and explicit logout or expiry invalidates the
  current session before any later HTTP projection or WebSocket upgrade request and cannot cause an
  upstream dial

#### Scenario: Upgrade authority is exact and fail-closed
- **WHEN** the raw upgrade handler on the fixed same-origin WebSocket route (owned by an
  adapter-node custom Node server) receives a missing or mismatched session, exact configured Host,
  exact configured Origin, exact session-bound CSRF proof, deployment mapping, or fixed upstream
  endpoint
- **THEN** the server refuses the upgrade before opening an upstream socket

#### Scenario: The bridge preserves the player protocol
- **WHEN** a bounded valid text message crosses either direction of an established bridge
- **THEN** the other socket receives the same complete `player/v1` payload bytes unchanged, while
  fragmentation, masking, compression, and control frames terminate independently on each hop and
  are not treated as `player/v1` document bytes; the bridge performs no player-protocol sequencing,
  automatic replay, adjudication, result correlation, or graph access, and remains a SemMachina
  application security responsibility that SHALL NOT be deferred as a `SemEngine` substrate ask

#### Scenario: The pinned message payload bound is explicit
- **WHEN** the current protocol version carries prose within its bounded 16 KiB envelope after
  escaping
- **THEN** the local bridge enforces a 262,144-byte complete WebSocket message payload bound on its
  upstream hop with deliberate headroom, and any future protocol expansion requires deliberate
  review before that bound changes

#### Scenario: Resource limits close abusive or dead sockets
- **WHEN** a client sends a non-text (binary) or oversized message, exceeds bounded
  complete-message payload size, per-direction buffering, per-session or process socket counts,
  ignores backpressure, or fails liveness/close deadlines
- **THEN** the bridge applies backpressure or closes the affected connection within its bounded
  policy without exposing the Bearer or degrading other sessions into unbounded buffering

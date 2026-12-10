# player-session-surface Specification

## Purpose
Defines the smallest honest player session: authenticate, submit an action, observe typed state,
and recover its durable result without moving engine authority into the client.
## Requirements
### Requirement: The creator surface uses the existing authenticated player protocol
The surface SHALL reach the existing authenticated `player/v1` WebSocket through its same-origin
bridge and SHALL use the current submission, delivery, and retrieval documents without extending or
translating the engine protocol. A submission SHALL contain exactly the required `protocol`, `text`, and
`idempotency_key` fields. Only `text` and `idempotency_key` are client-owned action data;
`protocol` is the required wire-version discriminator. The server SHALL continue to supply player,
campaign, scene, arrival, action, and channel identity.

#### Scenario: A creator submits an action through the canonical ingress
- **WHEN** an authenticated creator submits non-empty action text from the surface
- **THEN** the client sends one strict `player/v1` request containing `protocol`, `text`, and
  `idempotency_key`, and displays its typed accepted or refused response

#### Scenario: The browser does not claim engine identity
- **WHEN** the surface constructs a submission
- **THEN** only its text and idempotency key are client-owned action data, and it sends no player,
  campaign, scene, action, arrival, or connection identity

#### Scenario: A request extension is refused locally
- **WHEN** client code attempts to add an unknown field to a submit or retrieval request
- **THEN** the strict request encoder refuses it rather than sending an extended request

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
  player Bearer
- **THEN** it returns the same authentication refusal, creates no session, and causes no upstream
  WebSocket or graph dial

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
  are not treated as `player/v1` document bytes; the bridge creates no protocol document, replay,
  sequence, or correlation decision, performs no adjudication or graph access, and remains a
  SemMachina application security responsibility that SHALL NOT be deferred as a `SemEngine`
  substrate ask

#### Scenario: The pinned message payload bound is explicit
- **WHEN** the current protocol version carries prose within its bounded 16 KiB envelope after
  escaping
- **THEN** the local bridge enforces a 262,144-byte complete WebSocket message payload bound on its
  upstream hop with deliberate headroom, and any future protocol expansion requires deliberate
  review before that bound changes

#### Scenario: Resource limits close abusive or dead sockets
- **WHEN** a client sends a binary or oversized message, exceeds bounded complete-message payload
  size, per-direction buffering, or per-session/process socket counts, ignores backpressure, or
  fails liveness/close deadlines
- **THEN** the bridge closes the affected connection within its bounded policy without exposing the
  Bearer or degrading other sessions into unbounded buffering. Under normal traffic load, the bridge
  applies backpressure rather than buffering without limit

### Requirement: Session progress and failures are explicit states
The surface SHALL represent connection, submission, waiting, terminal delivery, typed refusal,
malformed-message failure, and reconnecting as distinct client states. It SHALL transition from
validated protocol discriminators and connection events rather than matching human-readable text.
An error SHALL preserve enough typed context to distinguish a correctable input refusal, a running
turn, a transport interruption, and a malformed or unsupported server document. Request documents
SHALL be exact and strict. Server frames and nested results SHALL tolerate additive unknown fields
while validating every known field. Unknown discriminators, unknown closed values, malformed data,
or contradictory known fields SHALL fail closed.

#### Scenario: An accepted action remains visibly in progress
- **WHEN** the server accepts a submission and no terminal result has arrived
- **THEN** the surface shows a waiting state associated with that submission rather than success,
  failure, or an enabled second submission

#### Scenario: A structured refusal stays structured
- **WHEN** the server refuses a submission with a closed code and optional field
- **THEN** the surface exposes that code and field to the error view without parsing its message

#### Scenario: An unknown wire document fails closed
- **WHEN** the socket receives an unknown discriminator, invalid closed value, malformed document,
  or contradictory known fields
- **THEN** the surface enters a typed protocol-error state and renders no partial result

#### Scenario: An additive server field is compatible
- **WHEN** a valid known server frame or nested result contains an additional unknown field
- **THEN** the parser validates and projects the known contract without rejecting the frame or
  exposing the unknown field as trusted application state

### Requirement: Reconnect never resubmits an uncertain action automatically
If a connection closes after submission, the surface SHALL retain the action's local correlation
and idempotency state, mark its outcome uncertain, reconnect, and use only the existing
authenticated result-retrieval operations: exact `action_id`, exact `turn_id`, or `latest`. It SHALL
NOT attempt retrieval by idempotency key and SHALL NOT automatically submit the action again.

Before sending a new action, the surface SHALL retrieve and store the current latest terminal
turn/action identity as that intent's pre-submit watermark; failure to establish the watermark
SHALL prevent the send. A canonical response that no terminal result exists SHALL establish an empty
watermark. If the client learned the intended action or turn identity before disconnect, it SHALL
recover by that exact identity. If neither intended canonical identity was learned, both `latest`
and player-scoped delivery SHALL be treated only as evidence that player activity occurred. Neither
an unchanged nor a changed identity SHALL be bound to the uncertain intent. The watermark MAY tell
the UI whether latest terminal activity changed, but SHALL NOT establish correlation.

Exact convergence SHALL require the intended canonical `action_id` or `turn_id`. Within the
unchanged protocol, the surface SHALL offer an explicit user-authorized recovery replay containing
exactly the retained action text and idempotency key; it SHALL NOT edit, regenerate, or send that
replay automatically. Before authorization, the UI SHALL explain that if the original submission
was accepted, replay converges idempotently and returns the same canonical IDs, while if it was not
accepted, authorization may submit the action now. An accepted replay SHALL supply the intended
canonical IDs, after which delivery or retrieval may correlate only an exact match. A replay refusal
SHALL remain a typed refusal; an `active_turn_id` carried by that refusal SHALL NOT be treated as the
intended turn identity. Delivery and retrieval remain subject to terminal-result identity/content
deduplication.

#### Scenario: Disconnect after send does not duplicate intent
- **WHEN** the socket closes after the client sends an action but before it receives acceptance
- **THEN** reconnect performs no automatic submission and the surface reports that acceptance is
  uncertain while it attempts canonical result recovery

#### Scenario: A completed turn survives reconnect
- **WHEN** the surface learned the intended canonical identity before disconnect and that turn
  resolves while its creator is disconnected
- **THEN** the reconnected surface obtains the exact authorized terminal result through delivery or
  retrieval and presents it once

#### Scenario: Latest does not bind the previous terminal to an uncertain action
- **WHEN** a previous terminal result exists, the surface records it as the pre-submit watermark,
  sends a new action, disconnects before learning acceptance or canonical IDs, and `latest` still
  returns the previous result while the new turn runs
- **THEN** the surface keeps the new action uncertain, does not render or associate the previous
  result with it, and requires explicit replay acceptance to learn the intended canonical identity

#### Scenario: Another connection cannot satisfy this surface's uncertain intent
- **WHEN** another connection for the same player submits an action after this surface records its
  watermark, this surface loses its own submission response or receives an active-turn refusal, and
  the other action changes `latest` or produces a player-scoped delivery
- **THEN** the changed result is evidence only and is not associated with this surface's uncertain
  intent; an `active_turn_id` is not adopted, and only a user-authorized replay that is accepted with
  canonical IDs can establish exact correlation

#### Scenario: The creator authorizes an exact recovery replay
- **WHEN** an action remains uncertain without intended canonical IDs and the creator authorizes
  replay after reading its idempotent-or-submit-now explanation
- **THEN** the surface sends exactly the retained text and idempotency key once, and an accepted
  answer supplies the intended IDs used for exact retrieval or delivery matching

### Requirement: One deployed surface represents one active world
The surface SHALL derive its active world from server deployment configuration and authenticated
session context. It SHALL expose no browser-supplied world namespace, arbitrary entity prefix, or
world-switching control.

#### Scenario: A creator cannot switch graph scope
- **WHEN** a creator opens the deployed surface
- **THEN** every session and projection is scoped to that deployment's one active world and no world
  selector is rendered

### Requirement: Canonical /play and /creator routes share one bounded session surface
The web surface SHALL serve `/play` as the canonical fiction-first player route and redirect
`GET /` to `/play` with a server-side `307` and relative `Location: /play`. `/play` SHALL render
player-first framing with collapsed mechanics by default and no creator controls. `/creator` SHALL
compose the same session surface with a local Fiction/Crunch presentation control granting zero
extra backend, protocol, or projection authority.

#### Scenario: Root redirects temporarily to the canonical /play route
- **WHEN** a client requests `GET /` behind the trusted HTTPS proxy
- **THEN** the server responds with HTTP `307` and literal relative `Location: /play` (ignoring
  query parameters), and a browser following the redirect lands on `/play` with HTTP `200`

#### Scenario: /play renders fiction-first player framing without creator controls
- **WHEN** a player opens `/play` and signs in
- **THEN** the sign-in screen (`World sign-in`) and session header show player-first framing
  without creator labels or Fiction/Crunch toggles, and terminal resolution cards default their
  mechanics disclosure closed

#### Scenario: /creator toggles presentation locally without extra authority or traffic
- **WHEN** a creator opens `/creator`, signs in, receives a terminal resolution, and toggles between
  Fiction and Crunch presentation controls in the creator header
- **THEN** the mechanics disclosure expands in Crunch mode and collapses in Fiction mode while the
  browser uses only the existing same-origin session endpoints and emits zero extra HTTP, GraphQL,
  or WebSocket requests on toggle

### Requirement: Authenticated sessions provide an explicit accessible Sign out control
Every authenticated state of the shared session surface SHALL expose an accessible `Sign out`
button wired to `LogoutRequested` and `POST /api/auth/logout`. Activating `Sign out` SHALL
immediately close the socket, clear local session state (ignoring stale world loads), and dispatch
`POST /api/auth/logout`. On valid logout, the server SHALL abort the lease and revoke the session
before returning HTTP `204` (`cache-control: no-store`) without a `Set-Cookie` header.

#### Scenario: Clicking Sign out tears down client state and revokes the server session on 204
- **WHEN** an authenticated participant on `/play` or `/creator` activates `Sign out` and
  `POST /api/auth/logout` succeeds with HTTP `204`
- **THEN** the surface immediately dispatches `LogoutRequested`, closes the player WebSocket,
  returns to the sign-in screen with cleared draft text, turn history, and world view, the `204`
  response omits `Set-Cookie`, and an isolated client replaying the pre-logout session cookie
  against `GET /api/world` receives HTTP `401`

#### Scenario: Delayed Sign out 204 response does not erase a subsequent sign-in across tabs
- **WHEN** a participant signs out of session A on `/play`, session A's `POST /api/auth/logout`
  `204` response is delayed, a subsequent sign-in mints session B (in the same tab or in another
  tab such as `/creator`, with or without Web Locks or `localStorage`), and session A's delayed
  `204` response arrives afterward
- **THEN** session B's cookie remains intact so session B's own `GET /api/world` request succeeds
  with HTTP `200`, while an isolated replay of session A's cookie against `GET /api/world` receives
  HTTP `401`

#### Scenario: Sign out remains available during world-load failure and protocol error
- **WHEN** an authenticated session enters world-projection failure or authenticated `protocol_error`
- **THEN** the `Sign out` button remains enabled in the session header and activating it
  immediately returns to the signed-out screen and dispatches `LogoutRequested`

#### Scenario: Re-signing in after Sign out ignores stale world loads and clears prior history
- **WHEN** a participant signs out while a world load is in flight (or after completing turns),
  signs in again, and the prior session's world load settles while the new session's world load is
  still pending
- **THEN** the stale world load from the prior authentication generation does not overwrite world
  state, error state, or loading status, the new session loads world projection freshly, and no
  prior turn history or draft text appears

### Requirement: A guided local launcher validates prerequisites, configures secrets safely, and requires spend consent
`task play` SHALL check for Node (printing install instructions if absent) and invoke guided play
mode in `web/tests/run-bellweather-surface.mjs` using one argument parser and supervisor. It SHALL
verify Docker, Go, npm/web dependencies, Playwright, and local ports with actionable fixes, guide
secret-safe `.env` setup from `.env.example`, validate and isolate only the selected config's keys,
require explicit spend consent before paid play, open `/play`, and clean up child groups on exit.

#### Scenario: Action-free prerequisite check and preflight succeed without a provider key or spend
- **WHEN** a user runs `--check` or action-free `--preflight` on Bellweather or `starter` (including
  a config declaring a non-Gemini `api_key_env` with `GEMINI_API_KEY` absent, or a valid
  organization other than `c360`) and with no `SEMMACHINA_PAID_SMOKE` set
- **THEN** both modes check prerequisites without a provider key or spend (POSIX host support,
  Docker daemon reachability, Go version, Node/npm and installed web dependencies, Playwright
  Chromium availability, and free loopback ports); check-only exits after reporting the result; on
  successful preflight, the runner starts the stack and runs the action-free browser journey on
  Bellweather and `starter` (passing the manifest-validated organization, platform, and namespace to
  the web server and presenter, preserving Bellweather's five-location assertions in their existing
  lane) verifying login, projection of the selected world's location, sign-out, and full teardown
  without invoking any model provider or prompting for spend consent

#### Scenario: Missing or unavailable prerequisites report actionable diagnostics without starting services
- **WHEN** `node` is absent when invoking `task play`, or Docker is unreachable, Go/npm/Playwright/web
  dependencies are missing, or a required loopback port (`4173`, `4181`, `43101`–`43103`) is occupied
- **THEN** on prerequisite failure, print the fix before building or starting services (lightweight
  read-only prerequisite probes such as `docker` or `go` are allowed) and exit non-zero

#### Scenario: Selected-config credentials are guided safely via .env and isolated from non-stack children
- **WHEN** guided play inspects the selected instance config's required `api_key_env` names
- **THEN** if any required key is missing it guides the user through configuring the ignored `.env`
  file from `.env.example` with safe file permissions (`0600`) without shell exports or exposing
  values and rerunning; when present at paid startup it validates only the selected config's required
  keys across both runner and stack, removes every selected key from build, surface, proxy, and
  browser child environments, and supplies the stack only the keys it needs

#### Scenario: Interactive paid launch requires explicit per-session spend consent and cleans up on exit
- **WHEN** a user starts an interactive paid guided play session
- **THEN** the runner names the active world and model endpoint(s), discloses that submitted turns
  incur provider charges without a session spend cap, refuses launch (including in non-interactive
  shells or when `.env` sets `SEMMACHINA_PAID_SMOKE=1`) unless the user explicitly types `yes`,
  opens `/play` in the headed browser with ephemeral sign-in and zero actions submitted during
  startup, and cleans up every owned child process group and NATS container on window close or
  `SIGINT`/`SIGTERM`


## ADDED Requirements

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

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
- **THEN** the sign-in screen and session header show player-first framing without creator labels or
  Fiction/Crunch toggles, and terminal resolution cards default their mechanics disclosure closed

#### Scenario: /creator toggles presentation locally without extra authority or traffic
- **WHEN** a creator opens `/creator`, signs in, receives a terminal resolution, and toggles between
  Fiction and Crunch presentation controls
- **THEN** the mechanics disclosure expands in Crunch mode and collapses in Fiction mode while the
  browser uses only the existing same-origin session endpoints and emits zero extra HTTP, GraphQL,
  or WebSocket requests on toggle

### Requirement: Authenticated sessions provide an explicit accessible Sign out control
Every authenticated state of the shared session surface SHALL expose an accessible `Sign out`
button wired to `LogoutRequested` and `POST /api/auth/logout`. Activating `Sign out` SHALL
invalidate the server session, close the player WebSocket, return to an empty sign-in screen, and
clear client draft text, turn history, and world state while ignoring stale in-flight world loads.

#### Scenario: Clicking Sign out invalidates server authority and clears client state
- **WHEN** an authenticated participant on `/play` or `/creator` activates `Sign out`
- **THEN** the surface dispatches `LogoutRequested`, sends `POST /api/auth/logout` with the session
  CSRF token, closes the player WebSocket, returns to the sign-in screen with cleared draft text,
  turn history, and world view, and subsequent `GET /api/world` requests with the prior session
  return HTTP `401`

#### Scenario: Sign out remains available during world-load failure and protocol error
- **WHEN** an authenticated session enters world-projection failure or authenticated `protocol_error`
- **THEN** the `Sign out` control remains enabled in the session header and activating it still
  terminates the session and returns to the signed-out screen

#### Scenario: Re-signing in after Sign out reloads world projection cleanly without prior history
- **WHEN** a participant signs out (including while a world load is in flight or after completing
  turns) and signs in again
- **THEN** any stale world load from the prior session is ignored, world projection loads freshly
  for the new session, and no prior turn history or draft text appears

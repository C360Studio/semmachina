# Split Canonical `/play` and `/creator` Surface Routes with Explicit Sign-Out

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:358fde9e0814

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Redirect the root address to the player page and remove creator framing from it.** Triggered when a visitor opens the root address or plays a session on the standard player page. The server temporarily redirects visitors from the root address to the player page, where the sign-in screen and session header present player-first language with narration leading by default and no creator-only toggles.
- **Compose the creator page over the shared session surface with a local presentation toggle.** Triggered when a creator opens the creator page to inspect turns with mechanics expanded. Both pages share the same world sign-in screen and session surface, while the creator page identifies itself beside a header control that switches between narration-first and mechanics-expanded resolution cards without changing server permissions or sending extra network requests.
- **Provide a visible sign-out button throughout every signed-in state with immediate local teardown and server-only logout revocation.** Triggered when a signed-in participant selects Sign out from the session header. The surface immediately closes the active socket, clears local draft text, turn history, and world data, returns to an empty sign-in screen, ignores any stale world load from the ended session, and sends `POST /api/auth/logout`. On success (`204`), the server revokes the session and aborts its lease without emitting a `Set-Cookie` cookie-clearing header, so the bounded `HttpOnly` cookie is powerless on replay (`401`) and a delayed sign-out response can never erase a newer sign-in's cookie in the same tab or another tab, eliminating any need for client-side cross-tab cookie locks.

## Why

Issue #10 identifies two usability and session-hygiene gaps in the SvelteKit surface verified at `9a229d9`:

1. `web/src/routes/+page.svelte:1-9` mounts `CreatorSurface` directly at `/` with hardcoded `Creator surface` copy (`web/src/lib/components/CreatorSurface.svelte:202,206,236`) and `'Authenticating creator.'` status text (`web/src/lib/player-session/session-view.ts:31`), leaving no clean player-first route and no `/creator` presentation dial outside the dev-only `/design` harness (`web/src/routes/design/+page.svelte:33-48`).
2. `session-machine.ts:1099-1130`, `session-controller.ts:135-147`, and `web/src/routes/api/auth/logout/+server.ts:1-9` already implement `LogoutRequested` -> `POST /api/auth/logout`, but no UI control dispatches it, `CreatorSurface.svelte:48-56,143-168` does not reset `worldLoadStarted`, `world`, `actionValue`, or `history` on sign-out, and `handleLogout` (`web/src/lib/server/surface-session.ts:289-292`) cleared the shared `__Host-semmachina_session` cookie name by `Max-Age=0`, allowing a delayed `204` response to erase a subsequent sign-in's replacement cookie.

## What Changes

- Replace `web/src/routes/+page.svelte` with `web/src/routes/+page.server.ts` issuing a `307` redirect to literal `/play`.
- Rename `CreatorSurface.svelte` to shared `SessionSurface.svelte` with one `"World sign-in"` form label, existing `presentation` prop plus an optional `headerControls` snippet, an accessible `Sign out` button in the authenticated `.app-header` wired to `LogoutRequested`, and `authenticationGeneration`-guarded teardown of session-owned world, draft, and history state.
- Add `web/src/routes/play/+page.svelte` (canonical fiction-first player route) and `web/src/routes/creator/+page.svelte` (composing `SessionSurface` with its `Creator` label and local Fiction/Crunch toggle inside `headerControls`).
- Update `handleLogout` (`web/src/lib/server/surface-session.ts:287-293`) to revoke the session and abort its lease and return `204` (`cache-control: no-store`) without `Set-Cookie: Max-Age=0`, keeping `session-controller.ts` free of client-side cookie/storage lock coordination while preserving same-continuation `destroy()` deliver-or-revoke cleanup.
- Update `session-view.ts:31` (`'Signing in.'`), `/design` harness (`LogoutRequested` handling), server/unit/component tests (including `surface-session.test.ts:285`), Playwright `custom-server.e2e.ts` (including same-tab and two-page delayed-logout oracle tests), and `bellweather-action-free-journey.ts` / `bellweather-surface.preflight.ts` (including isolated retained-cookie `401` server-revocation proof).

## Track

`design`: adds two Requirements to `openspec/specs/player-session-surface/spec.md` defining the `/play` + `/creator` route split and explicit sign-out surface contract (including server-only logout revocation without clearing the shared cookie name).

## Non-goals

- Upstream `SemEngine` substrate work (100% game-repo `web/` surface work; zero `SemEngine` asks).
- Changes to server authentication, `/api/auth/preauth`, `/api/auth/login`, session rotation, CSRF proof checks, `/api/world`, `/api/player` WebSocket bridge authority, concurrent multi-tab login/preauth serialization, or best-effort client logout error handling in `session-controller.ts`.
- Cross-route in-memory session transfer (navigating directly between `/play` and `/creator` starts a fresh client controller because `sessionCsrf` stays in memory only) or separate player vs. creator backend roles.

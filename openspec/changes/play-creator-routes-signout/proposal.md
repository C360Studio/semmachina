# Split Canonical `/play` and `/creator` Surface Routes with Explicit Sign-Out

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Redirect the root address to the player page and remove creator framing from it.** Triggered when a visitor opens the root address or plays a session on the standard player page. The server temporarily redirects visitors from the root address to the player page, where the sign-in screen and session header present player-first language with narration leading by default and no creator-only toggles.
- **Compose the creator page over the shared session surface with a local presentation toggle.** Triggered when a creator opens the creator page to inspect turns with mechanics expanded. The page reuses the exact same sign-in, action, map, and clock surface while adding a header control to switch between narration-first and mechanics-expanded resolution cards without changing any server permissions or sending extra network requests.
- **Provide a visible sign-out button throughout every signed-in state and clear session state immediately.** Triggered when a signed-in participant selects Sign out from the session header. The surface ends the active server session and socket, returns to an empty sign-in screen, discards local draft text, turn history, and world data, and ignores any in-flight world load from the ended session so a later sign-in starts cleanly.

## Why

Issue #10 identifies two usability and session-hygiene gaps in the SvelteKit surface verified at `9a229d9`:

1. `web/src/routes/+page.svelte:1-9` mounts `CreatorSurface` directly at `/` with hardcoded `Creator surface` copy (`web/src/lib/components/CreatorSurface.svelte:202,206,236`) and `'Authenticating creator.'` status text (`web/src/lib/player-session/session-view.ts:31`), leaving no clean player-first route and no `/creator` presentation dial outside the dev-only `/design` harness (`web/src/routes/design/+page.svelte:33-48`).
2. `session-machine.ts:1099-1130`, `session-controller.ts:135-147`, and `web/src/routes/api/auth/logout/+server.ts:1-9` already implement `LogoutRequested` -> `POST /api/auth/logout`, but no UI control dispatches it and `CreatorSurface.svelte:48-56,143-168` does not reset `worldLoadStarted`, `world`, `actionValue`, or `history` on sign-out.

## What Changes

- Replace `web/src/routes/+page.svelte` with `web/src/routes/+page.server.ts` issuing a `307` redirect to literal `/play`.
- Rename `CreatorSurface.svelte` to shared `SessionSurface.svelte` with player-first default framing, optional `surfaceRole` / `loginFormLabel` / `headerControls` slot, an accessible `Sign out` button in the authenticated header wired to `LogoutRequested`, and generation-guarded sign-out cleanup of world projection, draft action text, and turn history.
- Add `web/src/routes/play/+page.svelte` (canonical fiction-first player route) and `web/src/routes/creator/+page.svelte` (composing `SessionSurface` with a local Fiction/Crunch presentation control).
- Update `session-view.ts` (`canSignOut`, neutral `'Signing in.'` status), `/design` harness (`LogoutRequested` handling), unit/component tests, Playwright `custom-server.e2e.ts`, and `bellweather-action-free-journey.ts` / `bellweather-surface.preflight.ts`.

## Track

`design`: adds two Requirements to `openspec/specs/player-session-surface/spec.md` defining the `/play` + `/creator` route split and explicit sign-out surface contract.

## Non-goals

- Upstream `SemEngine` substrate work (100% game-repo `web/` surface work; zero `SemEngine` asks).
- Changes to server authentication, CSRF/cookie policy, `/api/auth/*`, `/api/world`, or `/api/player` WebSocket bridge authority.
- Cross-route in-memory session transfer (navigating directly between `/play` and `/creator` starts a fresh client controller because `sessionCsrf` stays in memory only) or separate player vs. creator backend roles.

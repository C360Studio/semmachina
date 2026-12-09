# Design: Split Canonical `/play` and `/creator` Surface Routes with Explicit Sign-Out

## Context

Verified in this session at `9a229d98109f43d7af010a828979854aa272657e`:

- `web/src/routes/+page.svelte:1-9`: mounts `CreatorSurface` directly at `/`; no `+page.server.ts`, `/play`, or `/creator` route exists.
- `web/src/lib/components/CreatorSurface.svelte:22-56,116-168,197-240`: hardcodes `Creator surface` (`:202,236`) and `aria-label="Creator login"` (`:206`); exposes `presentation?: Presentation` (`:26,43`) passed to `ResolutionCard` (`:277`); has no sign-out button; `worldLoadStarted` (`:48,164-166`), `world`/`worldLoading`/`worldError` (`:52-54`), `actionValue` (`:50`), and `history` (`:95-129`) are not cleared on transition to `signed_out` and `startWorldLoad` (`:143-156`) only checks `active`.
- `web/src/lib/components/presentation.ts:1-5` and `web/src/lib/components/resolution/ResolutionCard.svelte:60,257-260`: `Presentation = 'fiction' | 'crunch'` drives `<details class="mechanics" data-presentation={presentation} open={presentation === 'crunch'}>`.
- `web/src/lib/player-session/session-machine.ts:920,1099-1130`, `session-controller.ts:135-147`, `web/src/routes/api/auth/logout/+server.ts:1-9`, `web/src/lib/server/surface-session.ts:276-293`: `AuthenticateRequested` increments `authenticationGeneration`; `LogoutRequested` preserves `authenticationGeneration`, transitions immediately to `signed_out`, closes the socket, and dispatches a best-effort `POST /api/auth/logout` (client ignores response/failure); on `204`, `handleLogout` aborts `proof.controller`, deletes the server session, and clears `__Host-semmachina_session`.
- `web/src/lib/player-session/session-view.ts:10-35,70-72,106-118`: projects `showAction: hasAuthenticatedSession(state)` (which already guards `.app-header`) and uses `'Authenticating creator.'` at `:31`.
- `web/src/routes/design/+page.svelte:33-48` and `web/src/routes/design/harness.ts:180-229`: dev-only harness demonstrates the Fiction/Crunch toggle (`aria-pressed`) over `CreatorSurface`; `HarnessController.dispatch` ignores `LogoutRequested`.
- `web/tests/custom-server.e2e.ts:53-98`, `web/tests/bellweather-action-free-journey.ts:30-75`, `web/tests/bellweather-surface.preflight.ts:14-137`, `web/tests/bellweather-surface.demo.ts:171-206`, `web/tests/bellweather-retrieval-probe.ts:155-156`, `web/tests/loopback-https-proxy.mjs:15-34`: Playwright journeys load `browserOrigin`, follow HTTP redirects transparently, assert final `200`, and check same-origin `/api/*` allowlists and `World passphrase` / `Enter world`.

## Goals / Non-Goals

- **Goals:** Serve `/play` as the canonical fiction-first player route; redirect `/` to `/play` server-side with `307`; compose `/creator` over the shared session surface with presentation-only Fiction/Crunch controls; expose an accessible `Sign out` control across all authenticated states with immediate local teardown and verified server revocation on `204`.
- **Non-Goals:** New backend endpoints, new authorization roles, changing best-effort logout error semantics in `session-controller.ts`, upstream `SemEngine` changes, cross-route CSRF persistence, or cross-route navigation links inside `/play`.

## Decisions

### D1. Server-side `307` redirect from `/` to `/play` and player-first `/play` framing
- **Option A (Recommended):** Replace `web/src/routes/+page.svelte` with `web/src/routes/+page.server.ts` calling `redirect(307, '/play')` (literal relative path; ignores query parameters). Serve `/play` via `web/src/routes/play/+page.svelte` rendering `<SessionSurface />` (`<title>SemMachina</title>`, no creator copy or presentation toggle, default `presentation="fiction"`) and change `session-view.ts:31` to `'Signing in.'`.
  - *Cost:* ~25 LOC; keeps `World passphrase` and `Enter world` labels intact.
  - *Blast radius:* `web/src/routes/+page.server.ts`, `web/src/routes/play/+page.svelte`, `SessionSurface.svelte`, `session-view.ts`, route/E2E tests.
  - *Forecloses:* Rendering HTML directly at `/`; permanent `308`/`301` browser caching.
- **Option B:** Client-side `goto('/play', { replaceState: true })` or permanent `308`.
  - *Cost:* ~20 LOC. *Forecloses:* HTTP-level redirect for non-JS clients or future `/` flexibility.
- **Adopter seam:** Requests to `/` behind the trusted proxy receive `307` with relative `Location: /play`; browsers and Playwright `page.goto(origin)` land on `/play` with HTTP `200`.

### D2. Shared `SessionSurface` composition for `/creator` presentation-only controls
- **Option A (Recommended):** Rename `CreatorSurface.svelte` to `SessionSurface.svelte` using one accessible `aria-label="World sign-in"` form label on both routes and keeping only the existing `presentation?: Presentation` prop plus an optional Svelte 5 `headerControls?: Snippet` (no `surfaceRole` or `loginFormLabel` props). Compose `web/src/routes/creator/+page.svelte` over `<SessionSurface>` holding local `$state<Presentation>('fiction')` and passing its `Creator` identifier alongside the `role="group"` Fiction/Crunch toggle (`aria-pressed`) via `headerControls` (with `<title>SemMachina — Creator</title>`).
  - *Cost:* ~40 LOC; `/play` passes no `headerControls` and structurally cannot render creator UI.
  - *Blast radius:* `web/src/lib/components/SessionSurface.svelte`, `web/src/routes/{play,creator,design}/+page.svelte`, component & E2E tests.
  - *Forecloses:* Route-copy prop sprawl on `SessionSurface` and separate backend/projection paths for `/creator`.
- **Option B:** Duplicate the session page for `/creator` or add configurable copy/role props (`surfaceRole`, `loginFormLabel`).
  - *Cost:* Extra props or duplicated state wiring. *Forecloses:* Minimal shared-surface prop surface.
- **Adopter seam:** Passing no props to `<SessionSurface />` renders the canonical player surface; passing `presentation` + `headerControls` adds purely local header controls with zero backend authority.

### D3. Accessible `Sign out` in `.app-header` with `authenticationGeneration`-guarded teardown
- **Option A (Recommended):** Render `<button type="button" onclick={signOut}>Sign out</button>` directly inside `.app-header` (which already sits under `{#if sessionView.showAction}`, i.e. `hasAuthenticatedSession(state)` — no duplicate `canSignOut` view flag), covering `connecting`, `idle`, `waiting`, `reconnecting`, `recovery_required`, `refused`, `terminal`, world-load failure, and authenticated `protocol_error`. Clicking `Sign out` dispatches `{ type: 'LogoutRequested' }`, immediately closing the socket, tearing down client state, and firing the existing best-effort `POST /api/auth/logout` (which revokes the server session on `204`). In `SessionSurface.svelte`, reuse `sessionState.authenticationGeneration` instead of a parallel counter: capture `launchGeneration = sessionState.authenticationGeneration` when `startWorldLoad` launches, and apply success, error, and `worldLoading = false` updates only while `active && hasSessionCsrf(sessionState) && sessionState.authenticationGeneration === launchGeneration` (the authentication check is required because logout preserves `authenticationGeneration`). Consolidate the existing history reset and session-owned cleanup (`worldLoadStarted`, `world`, `worldLoading`, `worldError`, `actionValue`, `history`, `seenHistoryIdentities`, `lastFocusedTerminalIdentity`) on loss of authentication or `authenticationGeneration` change. Handle `LogoutRequested` in `web/src/routes/design/harness.ts`.
  - *Cost:* ~35 LOC + component and E2E/preflight tests (retaining the pre-logout session cookie in an isolated test client to verify `401` on `/api/world` after `204` logout).
  - *Blast radius:* `SessionSurface.svelte`, `design/harness.ts`, tests.
  - *Forecloses:* Duplicate view flags, parallel load counters, and false-positive browser-only cookie-deletion checks.
- **Option B:** Add a separate `canSignOut` flag and parallel `worldLoadGeneration` counter, or block UI sign-out on `/api/auth/logout` completion.
  - *Cost:* Redundant state/flags or breaking `session-controller.ts`'s non-blocking logout contract.
- **Adopter seam:** Existing `session-machine.ts`, `session-controller.ts`, `session-view.ts` (`showAction`), and `/api/auth/logout` contracts stay intact.

## Risks / Trade-offs

- **Best-effort client logout:** If `POST /api/auth/logout` fails at the network layer, the browser still enters `signed_out` locally and clears client state immediately while server session expiry remains bounded by `sessionTtlSeconds` (`surface-session.ts:178`).
- **Route navigation resets in-memory CSRF:** Direct browser navigation between `/play` and `/creator` unmounts the route and creates a new `SessionController` in `signed_out` state because `sessionCsrf` stays in JS memory only.
- **Preflight shared helper:** `bellweather-action-free-journey.ts` is shared by `bellweather-surface.real.e2e.ts`, so sign-out verification runs in `bellweather-surface.preflight.ts` after the authority audit.

## Migration Plan

1. Update `session-view.ts:31` (`'Signing in.'`), rename `CreatorSurface.svelte` -> `SessionSurface.svelte` with `"World sign-in"`, `headerControls` snippet, `Sign out` in `.app-header`, and `authenticationGeneration`-guarded teardown; update `/design` and `HarnessController`.
2. Add `/+page.server.ts` (`307` -> `/play`), `/play/+page.svelte`, and `/creator/+page.svelte`.
3. Add route, unit, component (including stale world load settling after re-sign-in while the new load is pending), and Playwright E2E/preflight tests (including isolated retained-cookie `401` server-revocation checks).
4. Run `task verify` and `task smoke:surface:preflight`; archive after approving review record.

## Open Questions

- None. All three decisions (D1–D3) carry recommended options accepted by approving this change at its `spec:queue` digest unless the owner names another.

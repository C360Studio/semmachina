# Design: Split Canonical `/play` and `/creator` Surface Routes with Explicit Sign-Out

## Context

Verified in this session at `9a229d98109f43d7af010a828979854aa272657e`:

- `web/src/routes/+page.svelte:1-9`: mounts `CreatorSurface` directly at `/`; no `+page.server.ts`, `/play`, or `/creator` route exists.
- `web/src/lib/components/CreatorSurface.svelte:22-56,116-168,197-240`: hardcodes `Creator surface` (`:202,236`) and `aria-label="Creator login"` (`:206`); exposes `presentation?: Presentation` (`:26,43`) passed to `ResolutionCard` (`:277`); has no sign-out button; `worldLoadStarted` (`:48,164-166`), `world`/`worldLoading`/`worldError` (`:52-54`), `actionValue` (`:50`), and `history` (`:95-129`) are not cleared on transition to `signed_out` and `startWorldLoad` (`:143-156`) only checks `active`.
- `web/src/lib/components/presentation.ts:1-5` and `web/src/lib/components/resolution/ResolutionCard.svelte:60,257-260`: `Presentation = 'fiction' | 'crunch'` drives `<details class="mechanics" data-presentation={presentation} open={presentation === 'crunch'}>`.
- `web/src/lib/player-session/session-machine.ts:920,1099-1130`, `session-controller.ts:100-147`, `web/src/routes/api/auth/logout/+server.ts:1-9`, `web/src/lib/server/surface-session.ts:213-293`: `AuthenticateRequested` increments `authenticationGeneration`; `LogoutRequested` preserves `authenticationGeneration`, transitions immediately to `signed_out`, closes the socket, and dispatches a best-effort `POST /api/auth/logout` (client ignores response/failure); `authenticate` performs the `if (destroyed) { await logout(sessionCsrf); return; }` vs `dispatch(Authenticated)` decision in the same continuation that receives the validated `sessionCsrf`. On the server, `handleLogin` (`:252-256`) rotates/revokes any previous session cookie, while `handleLogout` (`:287-292`) aborts `proof.controller`, deletes the session, and previously sent `set-cookie: clearCookie(SESSION_COOKIE)` (`Max-Age=0`), asserted in `web/src/lib/server/surface-session.test.ts:285`.
- `web/src/lib/player-session/session-view.ts:10-35,70-72,106-118`: projects `showAction: hasAuthenticatedSession(state)` (which already guards `.app-header`) and uses `'Authenticating creator.'` at `:31`.
- `web/src/routes/design/+page.svelte:33-48` and `web/src/routes/design/harness.ts:180-229`: dev-only harness demonstrates the Fiction/Crunch toggle (`aria-pressed`) over `CreatorSurface`; `HarnessController.dispatch` ignores `LogoutRequested`.
- `web/tests/custom-server.e2e.ts:53-98`, `web/tests/bellweather-action-free-journey.ts:30-75`, `web/tests/bellweather-surface.preflight.ts:14-137`, `web/tests/bellweather-surface.demo.ts:171-206`, `web/tests/bellweather-retrieval-probe.ts:155-156`, `web/tests/loopback-https-proxy.mjs:15-34`: Playwright journeys load `browserOrigin`, follow HTTP redirects transparently, assert final `200`, and check same-origin `/api/*` allowlists and `World passphrase` / `Enter world`.

## Goals / Non-Goals

- **Goals:** Serve `/play` as the canonical fiction-first player route; redirect `/` to `/play` server-side with `307`; compose `/creator` over the shared session surface with presentation-only Fiction/Crunch controls; expose an accessible `Sign out` control across all authenticated states with immediate local teardown and server-only `204` revocation so a delayed logout response can never erase a subsequent sign-in's cookie across same-tab or cross-tab sessions.
- **Non-Goals:** New backend endpoints, new authorization roles, client-side cross-tab cookie or storage locks, cross-tab serialization of simultaneous `preauth`+`login` attempts (which keep baseline `9a229d9` fail-closed `401` retry semantics), changing best-effort logout error semantics in `session-controller.ts`, upstream `SemEngine` changes, cross-route CSRF persistence, or cross-route navigation links inside `/play`.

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

### D3. Accessible `Sign out` in `.app-header`, `authenticationGeneration`-guarded teardown, and server-only logout revocation
- **Option A (Recommended — Owner-selected Round-4 resolution):**
  1. Render `<button type="button" onclick={signOut}>Sign out</button>` directly inside `.app-header` (under `{#if sessionView.showAction}`, i.e. `hasAuthenticatedSession(state)` — no duplicate `canSignOut` view flag), covering `connecting`, `idle`, `waiting`, `reconnecting`, `recovery_required`, `refused`, `terminal`, world-load failure, and authenticated `protocol_error`. Clicking `Sign out` dispatches `{ type: 'LogoutRequested' }`, immediately closing the socket, tearing down client state, and firing best-effort `POST /api/auth/logout`.
  2. In `SessionSurface.svelte`, reuse `sessionState.authenticationGeneration` (no parallel counter): capture `launchGeneration = sessionState.authenticationGeneration` at world-load launch, apply success, error, and `worldLoading = false` updates only while `active && hasSessionCsrf(sessionState) && sessionState.authenticationGeneration === launchGeneration`, and consolidate session-owned cleanup (`worldLoadStarted`, `world`, `worldLoading`, `worldError`, `actionValue`, `history`, `seenHistoryIdentities`, `lastFocusedTerminalIdentity`) on loss of authentication or `authenticationGeneration` change. Handle `LogoutRequested` in `web/src/routes/design/harness.ts`.
  3. In `handleLogout` (`web/src/lib/server/surface-session.ts:287-293`), abort `proof.controller`, delete the session from `sessions`, and return `204` with `headers: { 'cache-control': 'no-store' }` and **no** `set-cookie` header (`clearCookie(SESSION_COOKIE)` omitted). Keep `session-controller.ts` free of client-side cookie/storage locks (`navigator.locks`, `createStorageLockManager`, `createInMemoryLockManager` removed — restoring base `9a229d9`'s lock-free `session-controller.ts`, which already performs `if (destroyed) { await logout(sessionCsrf); return; }` vs `dispatch(Authenticated)` in the same continuation that receives the validated `sessionCsrf`). Because `204` carries no `Set-Cookie`, a delayed logout response from session A can never erase session B's replacement cookie in the same tab or any other tab across all browsers (with or without Web Locks or `localStorage`), while replay of A's cookie receives `401`; if B logs in before A's logout reaches the server, `handleLogin` (`:252-256`) already revokes A and `handleLogout` refuses A's mismatched CSRF against B (`401`) without affecting B.
  - *Cost:* ~35 LOC in `SessionSurface.svelte`/`harness.ts`, `-1` header in `surface-session.ts`, `0` LOC custom client locking, plus updated unit (`surface-session.test.ts:285`), component, and E2E/preflight tests (retaining session A's cookie for isolated `401` proof and delivering A's delayed `204` after B's login `200` to prove B's `/api/world` stays `200`).
  - *Blast radius:* `SessionSurface.svelte`, `design/harness.ts`, `surface-session.ts` (`handleLogout`), `session-controller.ts` (restored lock-free), tests.
  - *Forecloses:* Duplicate view flags, parallel load counters, and brittle browser-side Web Locks / `localStorage` mutexes.
- **Option B:** Retain `clearCookie(SESSION_COOKIE)` on `204` and attempt to serialize logout/login across tabs client-side via Web Locks + `localStorage` leases.
  - *Cost:* ~350 LOC custom lock machinery with lease-expiry, `pagehide`, clock-jump, and storage-denied failure modes. *Forecloses:* Cross-browser simplicity and delayed-delivery safety.
- **Adopter seam:** `session-machine.ts`, lock-free `session-controller.ts`, `session-view.ts` (`showAction`), `/api/auth/preauth`, `/api/auth/login`, `/api/world`, and `/api/player` keep their base `9a229d9` contracts; `POST /api/auth/logout` returns `204` (`cache-control: no-store`, no `set-cookie`) after revoking the server session and aborting its lease.

## Risks / Trade-offs

- **Dead cookie lingers until TTL or next login:** After `204` logout, the browser keeps the bounded `HttpOnly; Secure; SameSite=Strict` opaque token until `sessionTtlSeconds` expires or the next login overwrites it, but the server has already deleted the session and aborted its lease, so any replay returns `401` and never dials upstream.
- **Best-effort client logout:** If `POST /api/auth/logout` fails at the network layer, the browser still enters `signed_out` locally and clears client state immediately while server session expiry remains bounded by `sessionTtlSeconds` (`surface-session.ts:178`).
- **Concurrent simultaneous logins across two tabs:** Reconciled with base `9a229d9` — no cross-page exclusive-preauth mutex is added; two simultaneous logins overwrite the single `__Host-semmachina_preauth` cookie and any mismatched CSRF attempt fails closed with `401` (`AuthenticationRefused`) and can be retried cleanly.
- **Route navigation resets in-memory CSRF:** Direct navigation between `/play` and `/creator` creates a new `SessionController` in `signed_out` state because `sessionCsrf` stays in JS memory only.
- **Preflight shared helper:** `bellweather-action-free-journey.ts` is shared by `bellweather-surface.real.e2e.ts`, so sign-out verification runs in `bellweather-surface.preflight.ts` after the authority audit.

## Migration Plan

1. Update `session-view.ts:31` (`'Signing in.'`), rename `CreatorSurface.svelte` -> `SessionSurface.svelte` with `"World sign-in"`, `headerControls` snippet, `Sign out` in `.app-header`, and `authenticationGeneration`-guarded teardown; update `/design` and `HarnessController`.
2. Add `/+page.server.ts` (`307` -> `/play`), `/play/+page.svelte`, and `/creator/+page.svelte`.
3. Update `handleLogout` (`surface-session.ts:287-293`) to omit `clearCookie(SESSION_COOKIE)`, remove custom client-side cookie/storage locks from `session-controller.ts`, and update `surface-session.test.ts:285`, `session-controller.test.ts`, `custom-server.e2e.ts`, and `bellweather-surface.preflight.ts`.
4. Run `task verify`, `task smoke:surface:isolation`, and `task smoke:surface:preflight`; archive after approving review record.

## Open Questions

- None. All three decisions (D1–D3) reflect the owner's Round-4 selection and carry recommended options accepted by approving this change at its `spec:queue` digest.

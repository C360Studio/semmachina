# Design: Split Canonical `/play` and `/creator` Surface Routes with Explicit Sign-Out

## Context

Verified in this session at `9a229d98109f43d7af010a828979854aa272657e`:

- `web/src/routes/+page.svelte:1-9`: mounts `CreatorSurface` directly at `/`; no `+page.server.ts`, `/play`, or `/creator` route exists.
- `web/src/lib/components/CreatorSurface.svelte:22-56,116-168,197-240`: hardcodes `Creator surface` (`:202,236`) and `aria-label="Creator login"` (`:206`); exposes `presentation?: Presentation` (`:26,43`) passed to `ResolutionCard` (`:277`); has no sign-out button; `worldLoadStarted` (`:48,164-166`), `world`/`worldLoading`/`worldError` (`:52-54`), `actionValue` (`:50`), and `history` (`:95-129`) are not cleared on transition to `signed_out` and `startWorldLoad` (`:143-156`) only guards on `active`, not session generation.
- `web/src/lib/components/presentation.ts:1-5` and `web/src/lib/components/resolution/ResolutionCard.svelte:60,257-260`: `Presentation = 'fiction' | 'crunch'` already drives `<details class="mechanics" data-presentation={presentation} open={presentation === 'crunch'}>`.
- `web/src/lib/player-session/session-machine.ts:1099-1130`, `session-controller.ts:135-147`, `web/src/routes/api/auth/logout/+server.ts:1-9`, `web/src/lib/server/surface-session.ts:276-293`: `LogoutRequested` already transitions any authenticated state (`hasSessionCsrf`) to `signed_out`, closes the socket, and posts `POST /api/auth/logout` with `x-csrf-token`, aborting the server session lease and clearing `__Host-semmachina_session`.
- `web/src/lib/player-session/session-view.ts:10-20,31,106-118`: projects `showAction: hasAuthenticatedSession(state)` without `canSignOut`, and uses `'Authenticating creator.'` at `:31`.
- `web/src/routes/design/+page.svelte:33-48` and `web/src/routes/design/harness.ts:180-229`: dev-only harness already demonstrates the Fiction/Crunch button group (`aria-pressed`) over `CreatorSurface`, and `HarnessController.dispatch` currently ignores `LogoutRequested`.
- `web/tests/custom-server.e2e.ts:53-98`, `web/tests/bellweather-action-free-journey.ts:30-75`, `web/tests/bellweather-surface.preflight.ts:14-137`, `web/tests/bellweather-surface.demo.ts:171-206`, `web/tests/bellweather-retrieval-probe.ts:155-156`, `web/tests/loopback-https-proxy.mjs:15-34`: Playwright journeys load `browserOrigin` (`/`), follow HTTP redirects transparently, assert final `200`, and audit same-origin `/api/*` allowlists and `World passphrase` / `Enter world` labels.

## Goals / Non-Goals

- **Goals:** Serve `/play` as the canonical fiction-first player route; redirect `/` to `/play` server-side with `307`; compose `/creator` over the shared session surface with presentation-only Fiction/Crunch controls; expose an accessible `Sign out` control across all authenticated states with complete client-state teardown and server session invalidation.
- **Non-Goals:** New backend endpoints, new authorization roles, upstream `SemEngine` changes, cross-route persistent CSRF storage, or cross-route navigation links inside `/play`.

## Decisions

### D1. Server-side `307` redirect from `/` to `/play` and player-first `/play` framing
- **Option A (Recommended):** Replace `web/src/routes/+page.svelte` with `web/src/routes/+page.server.ts` calling SvelteKit `redirect(307, '/play')` (literal relative path; ignores query parameters). Serve `/play` via `web/src/routes/play/+page.svelte` rendering `<SessionSurface />` with player-first framing (`<title>SemMachina</title>`, no `Creator surface` badge, `aria-label="World sign-in"`, default `presentation="fiction"`, no presentation toggle) and change `session-view.ts:31` to `'Signing in.'`.
  - *Cost:* ~25 LOC; keeps `World passphrase` and `Enter world` labels intact for existing journeys.
  - *Blast radius:* `web/src/routes/+page.server.ts`, `web/src/routes/play/+page.svelte`, `SessionSurface.svelte`, `session-view.ts`, route/E2E tests.
  - *Forecloses:* Rendering page HTML directly at `/`; permanent browser caching (`308`/`301`) that would trap future `/` changes.
- **Option B:** Client-side `goto('/play', { replaceState: true })` in `+page.svelte` or permanent `308`.
  - *Cost:* ~20 LOC. *Forecloses:* HTTP-level redirect contract for non-JS/curl clients (client-side) or future flexibility at `/` (`308`).
- **Adopter seam:** Requests to `/` behind the trusted proxy receive `307` with relative `Location: /play`; browsers and Playwright `page.goto(origin)` land on `/play` with final status `200` and zero caller config changes.

### D2. Shared `SessionSurface` composition for `/creator` presentation-only controls
- **Option A (Recommended):** Rename `CreatorSurface.svelte` to `SessionSurface.svelte` (updating `/design` and tests) accepting optional `surfaceRole?: string`, `loginFormLabel?: string`, `presentation?: Presentation`, and Svelte 5 `headerControls?: Snippet`. Compose `web/src/routes/creator/+page.svelte` over `<SessionSurface>` holding only local `$state<Presentation>('fiction')` and passing a `role="group"` Fiction/Crunch button toggle (`aria-pressed`) via `headerControls`, plus `surfaceRole="Creator"` and `loginFormLabel="Creator sign-in"`.
  - *Cost:* ~45 LOC; `/play` structurally cannot render creator controls because it passes no `headerControls` or `surfaceRole`.
  - *Blast radius:* `web/src/lib/components/SessionSurface.svelte`, `web/src/routes/{play,creator,design}/+page.svelte`, component & E2E tests.
  - *Forecloses:* Baking creator-only UI branches into the shared session surface; coupling `/creator` to any separate backend or projection path.
- **Option B:** Duplicate the session page for `/creator` or add a `/api/creator/*` endpoint.
  - *Cost:* High duplication or security boundary expansion. *Forecloses:* Single shared session state machine and zero-authority guarantee.
- **Adopter seam:** Any route composing `<SessionSurface>` automatically inherits the full auth/WebSocket/world-projection/sign-out contract; passing no props yields the canonical player surface.

### D3. Explicit accessible `Sign out` control with generation-guarded client teardown
- **Option A (Recommended):** Expose `canSignOut: hasAuthenticatedSession(state)` on `SessionView` (`session-view.ts`) and render `<button type="button" onclick={signOut}>Sign out</button>` in `SessionSurface.svelte`'s `.app-header` whenever `sessionView.canSignOut` is true (covering `connecting`, `idle`, `waiting`, `reconnecting`, `recovery_required`, `refused`, `terminal`, world-load failure, and authenticated `protocol_error`). Dispatch `{ type: 'LogoutRequested' }` (existing `POST /api/auth/logout` + `CloseSocket` effects). On transition to `!hasSessionCsrf(next)`, increment `worldLoadGeneration` and reset `worldLoadStarted`, `world`, `worldLoading`, `worldError`, `actionValue`, `history`, `seenHistoryIdentities`, and `lastFocusedTerminalIdentity`; guard `startWorldLoad` completions against `worldLoadGeneration` so late responses from an ended session are discarded. Handle `LogoutRequested` in `web/src/routes/design/harness.ts`.
  - *Cost:* ~40 LOC + focused unit, component, and real-server E2E tests.
  - *Blast radius:* `SessionSurface.svelte`, `session-view.ts`, `design/harness.ts`, tests.
  - *Forecloses:* Silently trapping users in `worldError` or `protocol_error`, or leaking prior-session draft text / world data / history across sign-out and re-sign-in.
- **Option B:** Wire a button only in `idle` state without resetting `worldLoadStarted` / `worldLoadGeneration` / `actionValue`.
  - *Cost:* ~10 LOC. *Forecloses:* Escape from broken/reconnecting sessions and causes stale world/draft state on re-sign-in.
- **Adopter seam:** Existing `session-machine.ts`, `session-controller.ts`, and `/api/auth/logout` need zero changes; callers of `SessionSurface` get sign-out automatically.

## Risks / Trade-offs

- **Route navigation resets in-memory CSRF:** Direct browser navigation from `/play` to `/creator` unmounts the route and creates a new `SessionController` in `signed_out` state because `sessionCsrf` stays in JS memory (never `localStorage`/`sessionStorage`). Acceptable and preserves the existing security invariant.
- **Preflight shared helper:** `bellweather-action-free-journey.ts` is shared by `bellweather-surface.real.e2e.ts` (which submits turns after it), so sign-out verification runs in `bellweather-surface.preflight.ts` after the authority audit rather than inside `completeActionFreeJourney`.

## Migration Plan

1. Update `session-view.ts` (`canSignOut`, neutral status) and rename `CreatorSurface.svelte` -> `SessionSurface.svelte` with sign-out button, generation-guarded teardown, and composition props.
2. Add `/+page.server.ts` (`307` -> `/play`), `/play/+page.svelte`, and `/creator/+page.svelte`; update `/design` route and `HarnessController`.
3. Add route, unit, component, and Playwright E2E/preflight tests (`custom-server.e2e.ts`, `bellweather-action-free-journey.ts`, `bellweather-surface.preflight.ts`).
4. Run `task verify` and `task smoke:surface:preflight`; archive after approving review record.

## Open Questions

- None. All three decisions (D1–D3) carry recommended options accepted by approving this change at its `spec:queue` digest unless the owner names another.

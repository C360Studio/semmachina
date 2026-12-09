## 1. Approval

- [ ] 1.1 Approve `proposal.md`, `design.md`, and `specs/player-session-surface/spec.md` at the current `spec:queue` digest. Hold: OPEN-Q proposal awaits owner approval

## 2. Shared Session Surface & Sign-Out Teardown (D2, D3)

- [ ] 2.1 Update `web/src/lib/player-session/session-view.ts:10-35,106-118` to project `canSignOut: hasAuthenticatedSession(state)` on `SessionView` and replace `'Authenticating creator.'` (`:31`) with neutral `'Signing in.'`. Acceptance: unit tests in `web/src/lib/player-session/session-view.test.ts` verify `canSignOut` across `signed_out`, `authenticating`, active states, authenticated `protocol_error`, and unauthenticated correlation `protocol_error`, plus the neutral authenticating live status.
- [ ] 2.2 Rename `web/src/lib/components/CreatorSurface.svelte` (`:1-569`) to `web/src/lib/components/SessionSurface.svelte` with player-first default framing, optional `surfaceRole`, `loginFormLabel`, and Svelte 5 `headerControls` snippet props, an accessible `Sign out` button rendered in `.app-header` whenever `sessionView.canSignOut` is true (dispatching `{ type: 'LogoutRequested' }`), and `worldLoadGeneration`-guarded teardown clearing `worldLoadStarted`, `world`, `worldLoading`, `worldError`, `actionValue`, `history`, `seenHistoryIdentities`, and `lastFocusedTerminalIdentity` on sign-out. Update `web/src/routes/design/+page.svelte:1-49` and `web/src/routes/design/harness.ts:180-229` to use `SessionSurface` and handle `LogoutRequested`. Acceptance: component tests in `web/src/lib/components/SessionSurface.svelte.test.ts` verify player-first default framing, `Sign out` dispatch across active/world-error/protocol-error states, stale in-flight world load cancellation on sign-out, and clean re-sign-in with fresh world load and empty draft/history.

## 3. Canonical `/play`, Root Redirect, and `/creator` Routes (D1, D2)

- [ ] 3.1 Replace `web/src/routes/+page.svelte:1-9` with `web/src/routes/+page.server.ts` issuing `redirect(307, '/play')`, add `web/src/routes/play/+page.svelte` rendering `<SessionSurface />` with player-first title/framing, and add `web/src/routes/creator/+page.svelte` composing `<SessionSurface>` with `surfaceRole="Creator"`, `loginFormLabel="Creator sign-in"`, and a local presentation-only Fiction/Crunch `role="group"` control (`aria-pressed`) passed via `headerControls`. Acceptance: server unit test verifies `+page.server.ts` throws a `307` redirect to literal `/play`; component/browser tests verify `/play` omits creator labels and presentation toggles while `/creator` toggles `ResolutionCard` mechanics open/closed locally with zero extra network or WebSocket calls.

## 4. Playwright UI Journeys & Preflight Coverage (D1–D3)

- [ ] 4.1 Extend `web/tests/custom-server.e2e.ts:53-346` to prove (a) `GET /` returns `307` with relative `Location: /play` and browser navigation lands on `/play` without creator controls, (b) `/creator` renders the same session surface with local Fiction/Crunch toggling producing zero extra HTTP/GraphQL/WebSocket traffic (`auditBrowserBoundary` + `fixtureState`), and (c) clicking `Sign out` on `/play` and `/creator` sends `POST /api/auth/logout` (`204`), closes the socket, returns to an empty sign-in screen, invalidates `/api/world` (`401`), and permits clean re-sign-in. Acceptance: `npm --prefix web test` passes with zero skips.
- [ ] 4.2 Update `web/tests/bellweather-action-free-journey.ts:30-92` to assert the browser lands on `/play` with player-first framing (no creator labels/toggles) and visible `Sign out` button while staying signed in for `bellweather-surface.real.e2e.ts`, and extend `web/tests/bellweather-surface.preflight.ts:93-137` to exercise `Sign out` after the authority audit and confirm `/api/auth/logout` (`204`), return to sign-in, and `401` on `/api/world`. Acceptance: `task smoke:surface:preflight` passes cleanly with zero actions submitted.

## 5. Verify & Close

- [ ] 5.1 Run `task verify` and `task smoke:surface:preflight` in the worktree with zero skips and verify clean browser authority boundaries.
- [ ] 5.2 Archive `openspec/changes/play-creator-routes-signout` to `openspec/changes/archive/<date>-play-creator-routes-signout/` in one docs-only commit after the approving review record and before arming auto-merge.

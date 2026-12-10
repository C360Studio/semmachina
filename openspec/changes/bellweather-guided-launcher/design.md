# Design: Guided Bellweather Local Launcher and World-Agnostic Read Surface

## Context

Verified in this session at `7b0c66a37ea916f378a9f7df3ab449336494ae91`:

- `Taskfile.yml:257-270`, `README.md:38-82`, `docs/runbooks/creator-surface.md:11-36`: `demo:surface` requires manual `.env` creation, `SEMMACHINA_PAID_SMOKE=1` shell opt-in, and pre-installed dependencies; `smoke:surface:preflight` runs `node web/tests/run-bellweather-surface.mjs --preflight`.
- `web/tests/run-bellweather-surface.mjs:135-352` and `web/tests/bellweather-surface-contract.mjs:1-8,146-152,258-274,490-636,828-851`: owns `npm run build`, `go run ./cmd/bellweather-surface-stack`, manifest + diagnostic readiness polling, SvelteKit server + loopback TLS proxy (`4173`/`4181`/`43101`–`43103`), 32-byte ephemeral demo credential, secret sanitization, and POSIX process-group teardown. Hardcodes `MANIFEST_KEYS` (6 keys), `rowan`, `bellweather-maze`, `c360` prefix regex, `CHANGE-ME-bellweather-local-only-bearer`, and `URL: https://127.0.0.1:4181`.
- `web/tests/bellweather-surface.demo.ts:146,171-251` and `web/playwright.demo.config.ts:1-21`: launches headed Playwright Chromium with `ignoreHTTPSErrors: true`, auto-signs in using worker-scoped ephemeral credential, asserts location nodes matching `${worldPrefix}.world.location.*` and `submittedActions === 0`, detaches audit, emits `[surface-demo-bootstrap] presenter_ready`, and waits for page close.
- `cmd/bellweather-surface-stack/main.go:39-58,105-190,236-297`, `graphql.go:30-50,151-232`, `observer.go:345-387`: defaults to `configs/instance.gemini35-flash-lite.bellweather.example.json` and `fixtures/worlds/bellweather-maze`, keeps unused `templateID = "bellweather-maze"` (`:42`), hardcodes `"fete-green-place"` (`:155`) for `awaitGraphQL` and `"bellweather-case"` (`:169`) for `diagnosticHandler`, and unconditionally calls `obs.casePhase(ctx, caseID)` on `GET /ready` (`observer.go:354`) and `GET /turns/{turnID}` (`:374`).
- `internal/world/package.go:33-41,96-154`, `internal/world/place.go:13-30`, `internal/world/packagefs.go:11-31`, `internal/boot/engine.go:190-203`: `PackageDirectory` is stateless read-only `fs.FS`; `world.LoadPackage` validates that every scene has exactly one `scene.location.current` `LocalRef` to a location entity and sets `pkg.Mystery` (`nil` for non-mystery worlds like `fixtures/worlds/starter/entities.jsonl:1-9`); `engine.SceneID()` and `engine.PlayerID()` are already exported.
- `cmd/bellweather-surface-stack/main_test.go:913-957`: cross-language Go->Node contract test proving `buildReadyManifest` matches `parseStackManifest` + `buildWebServerEnvironment`.

## Goals / Non-Goals

- **Goals:** One documented `task play` guided launcher with ordered prerequisite checks and actionable diagnostics; secret-safe local `.env` API-key guidance without shell exports; explicit per-session provider-spend consent before paid turns; direct `/play` launch with clean child-process teardown; M7 world-package-agnostic read-surface readiness and optional `mystery.case` diagnostics; deterministic action-free proof (`task verify`, `task smoke:surface:preflight`).
- **Non-Goals:** Upstream `SemEngine` asks, edits to `internal/boot/` or `internal/world/`, new npm CLI dependencies, automatic installation of system tools, Windows native process groups, session-wide spend caps, or runtime world switching.

## Decisions

### D1. Single documented `task play` launcher reusing `run-bellweather-surface.mjs`
- **Option A (Recommended):** Add `task play` in `Taskfile.yml` invoking zero-dependency Node ESM `web/tests/launch-play.mjs` (backed by pure testable helpers in `web/tests/launcher-contract.mjs`), supporting `--check`, `--preflight`, and optional `--world <dir>` / `--config <file>` overrides (defaulting to Bellweather). Delegate stack/surface/proxy/Playwright supervision and POSIX process-group teardown to `web/tests/run-bellweather-surface.mjs` rather than duplicating supervision logic.
  - *Cost:* ~250 LOC Node ESM + ~15 LOC `Taskfile.yml` + Vitest tests + doc updates.
  - *Blast radius:* `Taskfile.yml`, `web/tests/{launch-play,launcher-contract,run-bellweather-surface,bellweather-surface-contract}.mjs`, `README.md`, `docs/runbooks/creator-surface.md`.
  - *Forecloses:* A second Go launcher duplicating Playwright/Node/TLS supervision, or third-party prompt npm packages.
- **Option B:** Build a standalone Go binary `cmd/semmachina-play` re-implementing prerequisite checks, web build, TLS proxy, and Playwright lifecycle.
  - *Cost:* ~600+ LOC Go duplicating `bellweather-surface-contract.mjs`. *Forecloses:* Single supervision path shared with `smoke:surface:preflight` and `demo:surface`.
- **Adopter seam:** Testers run `task play` (or `task play -- --check` / `--preflight` / `--world ... --config ...`); `task smoke:surface:preflight`, `task smoke:gemini:surface`, and `task demo:surface` stay intact.

### D2. Ordered prerequisite checks, masked `.env` key setup (`0600`), and explicit `yes` spend consent
- **Option A (Recommended):** Check prerequisites before building or spawning children: (1) POSIX host, (2) Docker CLI + daemon (`docker info`), (3) Go `>= 1.26`, (4) Node/npm + `web/node_modules`, (5) Playwright Chromium executable (`chromium.executablePath()` + `fs.access`), and (6) loopback ports `4173`, `4181`, `43101`–`43103` free — reporting all failures with exact fix commands. For paid interactive launch (skipped by `--check` / `--preflight`), derive required `api_key_env` names from the selected instance config (`GEMINI_API_KEY` for Bellweather), inspect process env then gitignored `.env` without printing values, and when absent on a TTY prompt with masked/suppressed echo and offer to save to `.env` (`0600`, atomic temp+rename, preserving unrelated lines). Always require explicit typed `yes` spend consent per interactive session after naming the world, model(s), and lack of session spend cap; fail closed in non-interactive shells and never treat `SEMMACHINA_PAID_SMOKE=1` in `.env` as consent.
  - *Cost:* ~150 LOC pure functions testable with injected fakes and zero live keys.
  - *Blast radius:* `web/tests/{launcher-contract,launch-play}.mjs`, `web/src/lib/server/launcher-contract.test.ts`.
  - *Forecloses:* Keys on argv, echoed secrets, or silent paid consent via `.env`.
- **Option B:** Keep `demo:surface`'s shell-export `GEMINI_API_KEY` and `SEMMACHINA_PAID_SMOKE=1` preconditions or accept bare Enter as consent.
  - *Cost:* 0 LOC. *Forecloses:* Non-developer onboarding and explicit spend consent required by #11.
- **Adopter seam:** Saved `.env` keys avoid shell exports on later runs while explicit spend consent still gates every paid session; `--check` and `--preflight` need neither key nor consent.

### D3. Reuse headed Playwright `/play` presenter for self-signed TLS, ephemeral sign-in, and exit cleanup
- **Option A (Recommended):** Launch headed Chromium via `run-bellweather-surface.mjs --demo` + `bellweather-surface.demo.ts`, updated to verify landing on `/play`, print `URL: https://127.0.0.1:4181/play` in the ready banner, and forward `--world` / `--config`. Reuses `ignoreHTTPSErrors: true`, fresh 32-byte ephemeral credential auto-sign-in (never printed or leaked to browser storage), zero-action bootstrap audit, and `cleanupOwnedProcessGroups` on window close or `SIGINT`/`SIGTERM`.
  - *Cost:* ~30 LOC across `run-bellweather-surface.mjs`, `bellweather-surface-contract.mjs`, and `bellweather-surface.demo.ts`.
  - *Blast radius:* Demo runner, demo spec, and `real-surface-demo-runner.test.ts`.
  - *Forecloses:* OS browser self-signed TLS errors, printed passphrases, and orphaned child stacks on window close.
- **Option B:** Open OS default browser (`open`/`xdg-open`) to `/play` and print the ephemeral passphrase in the terminal.
  - *Cost:* ~40 LOC + OS branching. *Forecloses:* Secret-free terminal output and automatic teardown when the window closes.
- **Adopter seam:** Closing Chromium or pressing Ctrl-C tears down every owned process group and Docker NATS container, leaving ports `4173`, `4181`, `43101`–`43103` free.

### D4. World-package-agnostic read-surface readiness, manifest metadata, and optional `mystery.case` diagnostics (M7)
- **Option A (Recommended):** In `cmd/bellweather-surface-stack`, retain Bellweather defaults (`-world fixtures/worlds/bellweather-maze`, `-config configs/instance.gemini35-flash-lite.bellweather.example.json`) and remove hardcoded `"fete-green-place"`, `"bellweather-case"`, and `templateID`:
  1. Load the validated package via `world.LoadPackage(packageRoot, world.LoadOptions{})` inside `cmd/bellweather-surface-stack` (zero `internal/boot/` edits) to resolve the active scene's unique `scene.location.current` target (`locationID`) for `awaitGraphQL`, `world_template` (`pkg.Manifest.ID`), `player_id` (`engine.PlayerID()`), and optional `caseID` (`""` if `pkg.Mystery == nil`, else composed from `pkg.Mystery.ID`).
  2. Emit non-secret `player_id` and `world_template` in stdout `manifest` (`parseStackManifest` accepts any valid 3-part `<org>.<platform>.<world_ns>` prefix), and read `player.credential` from the selected instance `-config` JSON inside `run-bellweather-surface.mjs` (never stdout/argv) for `SEMMACHINA_PLAYER_BEARER`.
  3. In `observer.go`, when `caseID != ""` keep exact `casePhase` invariants on `GET /ready` and `GET /turns/{turnID}`; when `caseID == ""`, `GET /ready` verifies authoritative `ENTITY_STATES` readback on `locationID` and `GET /turns/{turnID}` emits `"case_phase": null`.
  - *Cost:* ~90 LOC Go + ~40 LOC JS + Go/Vitest tests covering `bellweather-maze` and `starter`.
  - *Blast radius:* `cmd/bellweather-surface-stack/{main,graphql,observer}.go`, `web/tests/{bellweather-surface-contract,run-bellweather-surface}.mjs`, unit tests.
  - *Forecloses:* Hardcoded Bellweather entity IDs in the stack or runner.
- **Option B:** Add new accessors on `boot.Engine` (`internal/boot/`) or add a `--mystery=true/false` flag.
  - *Cost:* Touches `internal/boot/` or leaks world type into CLI flags. *Forecloses:* Pure M7 worlds-as-data derivation.
- **Adopter seam:** Any valid world package (`fixtures/worlds/bellweather-maze`, `fixtures/worlds/starter`, Milestone 3 chronicler/micro-delve packages) boots through `cmd/bellweather-surface-stack` and `/play` via `-world`/`-config` with zero launcher changes.

## Risks / Trade-offs

- **Local `.env` permissions and secrets:** Writing `.env` uses `0600` atomic temp+rename and strips secrets from all logs, error messages, child args, and browser environments; `.env` is already gitignored (`.gitignore:28`).
- **Port-check TOCTOU:** Checking loopback ports up front gives immediate diagnostics, while bind failures during startup remain handled by child supervision and full cleanup.
- **Double `world.LoadPackage` read:** Loading the small YAML/JSONL world package once in `cmd/bellweather-surface-stack` alongside `boot.New` costs milliseconds and avoids expanding `internal/boot/`'s API surface.
- **Existing proof scripts:** `prove-bellweather-surface-demo-interrupt.mjs:17,83` asserts exact `[surface-demo] presenter_ready` and `[surface-demo] stopped` markers — preserve both markers unchanged while updating only the URL line to `https://127.0.0.1:4181/play`.

## Migration Plan

1. Make `cmd/bellweather-surface-stack/{main,graphql,observer}.go` world-package agnostic (active scene location readiness, optional `mystery.case` diagnostics, `player_id` + `world_template` in manifest) with Go unit tests for `bellweather-maze` and `starter`.
2. Update `web/tests/{bellweather-surface-contract,run-bellweather-surface}.mjs` and `web/tests/bellweather-surface.demo.ts` for world-agnostic manifest/config handling, `--world`/`--config` args, and `/play` readiness verification.
3. Add `web/tests/launcher-contract.mjs`, `web/tests/launch-play.mjs`, `web/src/lib/server/launcher-contract.test.ts`, `task play` in `Taskfile.yml`, and docs in `README.md` + `docs/runbooks/creator-surface.md`.
4. Run `task verify`, `task smoke:surface:preflight`, and mutation checks; archive after approving review record.

## Open Questions

- None. All four decisions (D1–D4) carry recommended options accepted by approving this change at its `spec:queue` digest.

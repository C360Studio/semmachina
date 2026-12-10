# Design: Guided Bellweather Local Launcher and World-Agnostic Read Surface

## Context

Verified in this session at `7b0c66a37ea916f378a9f7df3ab449336494ae91`:

- `Taskfile.yml:5,257-270`, `README.md:38-82`, `docs/runbooks/creator-surface.md:11-36`: `Taskfile.yml:5` already loads `dotenv: ['.env']`; `demo:surface` requires `SEMMACHINA_PAID_SMOKE=1` and `GEMINI_API_KEY` preconditions; `smoke:surface:preflight` runs `node web/tests/run-bellweather-surface.mjs --preflight`.
- `web/tests/run-bellweather-surface.mjs:135-352` and `web/tests/bellweather-surface-contract.mjs:1-8,146-152,258-274,472,490-636,828-851,911`: owns build, stack, diagnostic readiness, SvelteKit server, loopback TLS proxy (`4173`/`4181`/`43101`–`43103`), ephemeral 32-byte demo credential, secret sanitization, and POSIX process-group teardown. Hardcodes `MANIFEST_KEYS` (6 keys), `rowan`, `bellweather-maze`, `c360` prefix regex (`:515`) and `SEMMACHINA_WORLD_ORG: 'c360'` (`:549`), `CHANGE-ME-bellweather-local-only-bearer`, `GEMINI_API_KEY` in `requirePaidRunnerEnvironment`/`buildGoEnvironment`/`sanitizeBrowserEnvironment` (`:595-636`), non-null `case_phase` in `parseDiagnosticSnapshot` (`:911`), and `URL: https://127.0.0.1:4181` (`:148`).
- `web/tests/bellweather-action-free-journey.ts:7-13,84-92` and `web/tests/bellweather-surface.preflight.ts:93-171`: `completeActionFreeJourney` hardcodes five Bellweather locations (`fete-green-place` .. `river-cottage-place`); `bellweather-surface.demo.ts:146,171-251` rejects non-`c360` prefixes at `:146` while asserting `[data-node-id^="${worldPrefix}.world.location."]` generically.
- `cmd/bellweather-surface-stack/main.go:39-58,90-190,236-297`, `graphql.go:30-50,151-232`, `observer.go:345-387`: defaults to `configs/instance.gemini35-flash-lite.bellweather.example.json` and `fixtures/worlds/bellweather-maze`; hardcodes `GEMINI_API_KEY` in `requirePaidOptIn` (`:91,261-269`), unused `templateID` (`:42`), `"fete-green-place"` (`:155`), `"bellweather-case"` (`:169`), and unconditional `obs.casePhase(ctx, caseID)` on `GET /ready` (`observer.go:354`) and `GET /turns/{turnID}` (`:374`).
- `internal/boot/config.go:122`, `internal/boot/engine.go:190-203`, `internal/world/{package.go:33-41,96-154,place.go:13-30,packagefs.go:11-31}`, `fixtures/worlds/starter/entities.jsonl:1-9`, `configs/instance.gemini36-flash.example.json:1-58`: `cfg.Models.Endpoints[*].APIKeyEnv` exposes required provider key env names; `world.LoadPackage` validates unique `scene.location.current` per scene and sets `pkg.Mystery` (`nil` for `starter`, whose scene `gatehouse` places at `gatehouse-place`); `engine.SceneID()` and `engine.PlayerID()` are exported.
- `cmd/bellweather-surface-stack/main_test.go:913-957`: cross-language Go->Node manifest test.

## Goals / Non-Goals

- **Goals:** One documented `task play` command exposing guided play as a mode of `run-bellweather-surface.mjs` with an upfront `node` check in `Taskfile.yml`; actionable prerequisite checks; `.env` configuration guidance from `.env.example` with safe file permissions; selected-config credential validation/sanitization end-to-end; explicit per-session spend consent; headed `/play` launch + teardown; M7 world-package-agnostic read-surface readiness and optional `mystery.case` diagnostics; action-free browser proof on both Bellweather and `starter`.
- **Non-Goals:** Upstream `SemEngine` asks, edits to `internal/boot/` or `internal/world/`, a second launcher CLI/contract module, masked TTY editor, custom dotenv parser/upsert, automatic tool installation, Windows native process groups, session spend caps, or runtime world switching.

## Decisions

### D1. Expose guided play as a mode of `run-bellweather-surface.mjs` with `node` check in `Taskfile.yml`
- **Option A (Recommended):** Expose guided play as a mode (`--play`, plus `--check` for prerequisite-only checks and optional `--world <dir>` / `--config <file>` overrides) of the existing surface runner (`web/tests/run-bellweather-surface.mjs`), using one argument parser (`parseSurfaceRunnerArguments` in `web/tests/bellweather-surface-contract.mjs`) and the existing process supervisor. In `Taskfile.yml`, `task play` checks for `node` before invoking the runner and prints an actionable Node install instruction when absent.
  - *Cost:* ~120 LOC inside existing `bellweather-surface-contract.mjs` and `run-bellweather-surface.mjs` + ~10 LOC in `Taskfile.yml`.
  - *Blast radius:* `Taskfile.yml`, `web/tests/{run-bellweather-surface,bellweather-surface-contract}.mjs`, `README.md`, `docs/runbooks/creator-surface.md`.
  - *Forecloses:* Second CLI script, separate contract module, and duplicated argument parsing/supervision.
- **Option B:** Add a separate Node CLI (`launch-play.mjs`) + separate `launcher-contract.mjs` module or Go launcher binary.
  - *Cost:* ~250–600 LOC duplicating supervision and still unable to diagnose missing Node from inside Node. *Forecloses:* Single runner contract.
- **Adopter seam:** Testers run `task play` (or `task play -- --check` / `--world ... --config ...`); `task smoke:surface:preflight`, `task smoke:gemini:surface`, and `task demo:surface` remain intact.

### D2. Actionable prerequisite checks, `.env.example` guidance, selected-config credential isolation, and explicit spend consent
- **Option A (Recommended):** Before starting services in `--play` / `--check` / `--preflight`, check POSIX support, Docker daemon reachability, Go `>= 1.26`, npm + `web/node_modules`, Playwright Chromium availability, and required loopback ports (`4173`, `4181`, `43101`–`43103`), failing closed with exact remediation commands. Derive required `api_key_env` names from the selected instance `-config` JSON (`model_registry.endpoints[*].api_key_env` in both Node and Go). Because `Taskfile.yml:5` already loads `.env`, guide the user through configuring the ignored `.env` from `.env.example` with safe permissions (`chmod 600 .env`, flagging overly permissive `.env` modes) without shell exports or exposing values, then rerunning `task play`. Validate the selected config's required keys at paid startup across BOTH `bellweather-surface-contract.mjs` (`requirePaidRunnerEnvironment`/`buildGoEnvironment`) and `cmd/bellweather-surface-stack/main.go` (`requirePaidOptIn` run after `loadConfig`, removing `GEMINI_API_KEY`-only hardcoding); remove every selected key (plus `GEMINI_API_KEY`) from all non-stack child environments (`sanitizeBrowserEnvironment`) and supply the stack only the keys it needs (using synthetic per-key placeholders only in action-free `--preflight` where zero actions run). Require explicit interactive `yes` spend consent per `--play` session (failing closed in non-TTY shells and never treating `SEMMACHINA_PAID_SMOKE=1` in `.env` as consent).
  - *Cost:* ~130 LOC across `bellweather-surface-contract.mjs`, `run-bellweather-surface.mjs`, `cmd/bellweather-surface-stack/main.go` + Vitest/Go tests including an alternate-key-name config with `GEMINI_API_KEY` absent.
  - *Blast radius:* Runner contract/supervisor, Go stack opt-in check, tests.
  - *Forecloses:* Masked TTY editor, custom dotenv parser/upsert, `GEMINI_API_KEY`-only hardcoding, and leaking non-Gemini provider keys to build/browser children.
- **Option B:** Keep `GEMINI_API_KEY` hardcoded or build a custom masked `.env` editor/upsert inside Node.
  - *Cost:* Breaks non-Gemini configs or adds unnecessary secret-editing/dotenv machinery. *Forecloses:* Ponytail minimalism and alternate-provider configs.
- **Adopter seam:** Copying `.env.example` to `.env` (`0600`) eliminates shell exports in normal play; explicit interactive `yes` gates every paid `--play` session; `--check` and `--preflight` require zero keys and zero spend.

### D3. Keep headed Playwright `/play` presenter and prove action-free browser journey on Bellweather and `starter`
- **Option A (Recommended):** Keep the headed Playwright `/play` presenter (`run-bellweather-surface.mjs --demo` / `--play` + `bellweather-surface.demo.ts`), updating it to verify landing on `/play`, print `URL: https://127.0.0.1:4181/play` (preserving `[surface-demo] presenter_ready` / `[surface-demo] stopped`), and accept `--world` / `--config`. Validate the three-part world prefix at the manifest boundary (`parseStackManifest`), pass its organization, platform, and namespace to the web server (`buildWebServerEnvironment`), and use the validated prefix in the presenter (removing the redundant `c360`-only check at `bellweather-surface.demo.ts:146`). Parameterize `web/tests/bellweather-action-free-journey.ts` so `bellweather-maze` keeps its exact five-location fixture assertions in the existing lane while any other selected world (`starter`) asserts projection of its manifest-supplied `readiness_location_id` (plus login, sign-out, and teardown). Run the action-free browser journey on Bellweather and `starter` with matching instance configs, exercising one existing fixture with a valid organization other than `c360`.
  - *Cost:* ~45 LOC across `bellweather-surface.demo.ts`, `bellweather-action-free-journey.ts`, `bellweather-surface.preflight.ts`, and `run-bellweather-surface.mjs`.
  - *Blast radius:* Surface demo/preflight Playwright specs and runner contract tests.
  - *Forecloses:* Hardcoded five-location failure when running `--preflight --world fixtures/worlds/starter`, and OS browser TLS/teardown regressions.
- **Option B:** Open the OS default browser or only unit-test `starter` manifests without running `/play` preflight against `starter`.
  - *Cost:* Leaves `starter` browser projection unproved or drops automatic cleanup. *Forecloses:* End-to-end M7 proof on `/play`.
- **Adopter seam:** `task smoke:surface:preflight` preserves every Bellweather assertion; `--preflight --world fixtures/worlds/starter --config <starter-config>` proves `starter` reaches `/play` end-to-end with zero actions or spend.

### D4. Reuse GraphQL location readiness proof, skip `mystery.case` when absent, and align null `case_phase` consumer
- **Option A (Recommended):** In `cmd/bellweather-surface-stack/main.go`, keep Bellweather defaults and resolve the loaded package via `world.LoadPackage` (zero `internal/boot/` edits) to derive: active scene's `scene.location.current` target (`locationID`), `world_template` (`pkg.Manifest.ID`), `player_id` (`engine.PlayerID()`), and optional `caseID` (`""` when `pkg.Mystery == nil`, else composed from `pkg.Mystery.ID`). Complete the existing `awaitGraphQL` probe against `locationID` before advertising readiness (`buildReadyManifest` emits non-secret `player_id`, `world_template`, and `readiness_location_id`; `run-bellweather-surface.mjs` reads `player.credential` from `-config` JSON, never stdout/argv). In `observer.go`, check `obs.casePhase(ctx, caseID)` on `GET /ready` and `GET /turns/{turnID}` when `caseID != ""` and skip that check when `caseID == ""` (no duplicate raw `ENTITY_STATES` location probe on `GET /ready`; `GET /turns/{turnID}` emits `"case_phase": null`). Align `parseDiagnosticSnapshot` (`web/tests/bellweather-surface-contract.mjs:911`) to accept `case_phase: null` for worlds without a mystery while keeping Bellweather acceptance asserting `'discovery'`.
  - *Cost:* ~80 LOC Go + ~40 LOC JS + Go/Vitest tests for Bellweather and `starter`.
  - *Blast radius:* `cmd/bellweather-surface-stack/{main,graphql,observer}.go`, `web/tests/{bellweather-surface-contract,run-bellweather-surface}.mjs`, unit tests.
  - *Forecloses:* Hardcoded Bellweather entity IDs, duplicate readiness probes, and consumer rejection of null `case_phase`.
- **Option B:** Add a duplicate raw `ENTITY_STATES` location read on `GET /ready` or expand `boot.Engine` APIs.
  - *Cost:* Redundant proof or unnecessary `internal/boot/` blast radius. *Forecloses:* Minimal readiness seam.
- **Adopter seam:** Any valid world package boots through `cmd/bellweather-surface-stack` and `/play`; Bellweather preserves its exact `mystery.case` readiness and `case_phase` invariants.

## Risks / Trade-offs

- **Local `.env` hygiene:** Never parses or prints `.env` secret values in Node; `Taskfile.yml:5` loads `.env` natively while `--play` warns on overly permissive `.env` file modes and points to `chmod 600 .env`.
- **Port-check TOCTOU:** Up-front loopback port checks provide fast remediation; bind races remain handled by child supervision and full POSIX process-group teardown.
- **Proof markers:** `prove-bellweather-surface-demo-interrupt.mjs:17,83` asserts exact `[surface-demo] presenter_ready` and `[surface-demo] stopped` lines; keep both unchanged.

## Migration Plan

1. Update `cmd/bellweather-surface-stack/{main,graphql,observer}.go`: package-derived readiness location, config-derived `api_key_env` validation after `loadConfig`, non-secret `player_id`/`world_template`/`readiness_location_id` manifest fields, and optional `mystery.case` check (`"case_phase": null` when absent).
2. Update `web/tests/{bellweather-surface-contract,run-bellweather-surface}.mjs`, `bellweather-action-free-journey.ts`, `bellweather-surface.preflight.ts`, and `bellweather-surface.demo.ts`: unified `--play`/`--check`/`--world`/`--config` parsing, prerequisite checks (check-only exits after reporting; prerequisite failure prints the fix before building or starting services), `.env.example` guidance, selected-key sanitization/forwarding, explicit `yes` consent, manifest-validated org/platform/namespace propagation to server and presenter, nullable `case_phase` consumer, and world-agnostic `/play` projection checks.
3. Add `task play` (with `node` check) in `Taskfile.yml`, update `README.md` + `docs/runbooks/creator-surface.md`, run `task verify` plus action-free browser journeys on Bellweather and `starter` (including a valid organization other than `c360` and an alternate-key-name config with `GEMINI_API_KEY` absent), and archive after approving review.

## Open Questions

- None. All four decisions (D1–D4) incorporate the proposal judge's required changes and carry recommended options accepted at the `spec:queue` digest.

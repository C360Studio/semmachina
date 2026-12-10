# Guided Bellweather Local Launcher with Prerequisite Checks, Spend Consent, and World-Agnostic Read Surface

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:a6b0bbdd214a

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Expose guided play as a mode of the existing local stack runner with an upfront Node check.** Triggered when a tester runs the documented play command from the repository root. Instead of adding a second launcher program, the play task first checks that Node is installed with an install instruction if missing, then reuses the existing runner's single argument parser and process supervisor while keeping existing smoke commands intact.
- **Check prerequisites with actionable fixes, guide local file key setup, follow selected keys safely, and require explicit spend consent.** Triggered whenever a tester checks their machine or launches a local play session. Missing container, Go, web dependency, browser, or port prerequisites fail before services start with exact fix commands; missing keys guide the user through configuring the ignored local settings file from the example template with safe file permissions and rerunning without shell exports or exposing values; only the selected configuration's required keys reach the stack and are stripped from every other child process; and every interactive paid session requires an explicit typed confirmation while check-only and action-free preflight need no key and spend nothing.
- **Keep the headed managed browser window for player sign-in and prove both starter worlds reach the player page.** Triggered once the stack is ready during guided play or action-free preflight. The managed browser opens the player page with transparent local encryption, ephemeral automatic sign-in, zero startup actions, and automatic cleanup on close or interrupt, while action-free browser verification proves login, location projection, sign-out, and teardown on both Bellweather and the starter world without weakening Bellweather's existing fixture checks.
- **Derive read-surface readiness and optional mystery checks from the loaded world package without duplicate probes.** Triggered whenever the read-surface stack starts Bellweather or another world package. The stack completes its existing graph probe against the loaded package's active scene location before advertising readiness, checks the mystery case when present and skips that check otherwise, and aligns the turn diagnostic consumer with a null case phase for non-mystery worlds.

## Why

Issue #11 identifies two adoption blockers verified at `7b0c66a`:

1. Non-developer testers face multi-step setup (`task frontend:install`, `task frontend:install:browsers`, manual `.env` creation, and `SEMMACHINA_PAID_SMOKE=1 task demo:surface` in `Taskfile.yml:257-266`, `README.md:45-62`) with cryptic late failures and shell-level spend ambiguity.
2. `cmd/bellweather-surface-stack/main.go:42,155,169,261-269`, `observer.go:354,374`, `web/tests/bellweather-surface-contract.mjs:531,536,556,595-636,911`, and `web/tests/bellweather-action-free-journey.ts:7-13,84-92` hardcode Bellweather location/case/template/player identities and `GEMINI_API_KEY`, blocking non-mystery RPG worlds (`fixtures/worlds/starter`, Milestone 3 chronicler/micro-delve packages) and alternate provider-key configs from booting through `/play` (M7 worlds-as-data).

## What Changes

- Add `task play` in `Taskfile.yml` (checking for `node` with install instructions when absent, relying on existing `dotenv: ['.env']`) invoking guided play mode (`--play`, plus `--check` and optional `--world`/`--config`) inside the existing `web/tests/run-bellweather-surface.mjs` and `web/tests/bellweather-surface-contract.mjs` argument parser and supervisor.
- Add actionable prerequisite checks (POSIX, Docker daemon, Go `>= 1.26`, npm + `web/node_modules`, Playwright Chromium, free loopback ports), secret-safe `.env` guidance from `.env.example` (including `chmod 600 .env` check/guidance), selected-config credential validation/sanitization across both Node runner and Go stack, and explicit interactive `yes` spend consent.
- Update `cmd/bellweather-surface-stack/{main,graphql,observer}.go` to derive GraphQL readiness from the active scene location, validate only the selected config's `api_key_env` keys at paid startup, emit non-secret `player_id`, `world_template`, and `readiness_location_id` in the ready manifest, and check `mystery.case` only when present (returning `"case_phase": null` otherwise); align `parseDiagnosticSnapshot` (`bellweather-surface-contract.mjs:911`).
- Prove the action-free browser journey on both Bellweather and `starter` with matching instance configs (preserving Bellweather's five-location assertions in their existing lane), test a config using a different key name with `GEMINI_API_KEY` absent (including no-spend preflight), and update `README.md` and `docs/runbooks/creator-surface.md`.

## Track

`design`: adds Requirements across two capabilities (`openspec/specs/player-session-surface/spec.md` and `openspec/specs/runtime-composition/spec.md`) defining the guided local launcher and world-package-agnostic read-surface readiness contracts.

## Non-goals

- Upstream `SemEngine` substrate work (100% game-repo work across `cmd/bellweather-surface-stack/`, `web/`, `Taskfile.yml`, and docs; zero `SemEngine` asks).
- Changes to `internal/boot/`, `internal/world/`, `web/src/lib/server/deployment-config.ts`, or browser/server authentication boundaries; separate CLI wrappers, masked TTY editors, custom dotenv parsers, Windows native process groups, session spend caps, or runtime world switching.

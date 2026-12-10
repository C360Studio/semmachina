# Guided Bellweather Local Launcher with Prerequisite Checks, Spend Consent, and World-Agnostic Read Surface

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Provide one documented guided play command backed by the existing local stack runner.** Triggered when a tester starts a local play session from the repository root. Instead of juggling manual build, environment, and run commands, the tester runs one documented command that checks prerequisites, starts the stack, and cleans up every local process on exit while keeping existing automation and smoke commands intact.
- **Check prerequisites up front, guide hidden local key setup, and ask for explicit spend consent each session.** Triggered whenever a tester launches a local play session or checks their machine before playing. Missing tools, stopped container services, absent web or browser dependencies, or busy local ports fail immediately with copy-paste fix commands; a missing provider key can be entered privately without appearing on screen and saved to the local ignored settings file; and every interactive paid session requires an explicit typed confirmation before any paid turn can run, while check-only and action-free startup verification need no key and spend nothing.
- **Open the player page in the managed local browser window with automatic session sign-in and window-close cleanup.** Triggered once the local stack is ready during a guided play session. The launcher opens the player page directly without self-signed security warnings or printed passphrases, hands control to the player with zero actions sent during startup, and tears down every background service as soon as the window closes or the user interrupts the terminal.
- **Derive read-surface readiness, session identity, and optional mystery checks from the loaded world package.** Triggered whenever the local launcher or read-surface stack starts the default Bellweather world or another world package. Bellweather stays the default starter experience with full mystery checks, while non-mystery worlds derive their readiness location and session identity from the loaded package and skip mystery-only checks so any world package boots cleanly on the player page without launcher changes.

## Why

Issue #11 identifies two adoption blockers verified at `7b0c66a`:

1. Non-developer testers face multi-step setup (`task frontend:install`, `task frontend:install:browsers`, manual `.env` creation, and `SEMMACHINA_PAID_SMOKE=1 task demo:surface` in `Taskfile.yml:257-266` and `README.md:45-62`) with cryptic late failures if Docker, Go, Node, Playwright, or ports are unavailable and shell-level spend ambiguity.
2. `cmd/bellweather-surface-stack/main.go:42,155,169` and `observer.go:354,374` hardcode `"fete-green-place"`, `"bellweather-case"`, and `mystery.case` readiness, while `web/tests/bellweather-surface-contract.mjs:531,536,556` hardcodes `"rowan"`, `"bellweather-maze"`, and the Bellweather bearer — blocking non-mystery RPG packages (`fixtures/worlds/starter`, Milestone 3 chronicler/micro-delve worlds) from booting through `/play` (M7 worlds-as-data).

## What Changes

- Add `task play` in `Taskfile.yml` backed by zero-dependency Node ESM launcher `web/tests/launch-play.mjs` and pure testable contract helpers in `web/tests/launcher-contract.mjs` (`--check`, `--preflight`, `--world`, `--config`).
- Implement ordered prerequisite checks (POSIX, Docker daemon, Go >= 1.26, Node/npm + `web/node_modules`, Playwright Chromium binary, free loopback ports `4173`/`4181`/`43101`–`43103`) with actionable remediation commands, masked TTY API-key entry into gitignored `.env` (`0600`), and explicit interactive `yes` spend consent before paid play.
- Update `web/tests/run-bellweather-surface.mjs`, `web/tests/bellweather-surface-contract.mjs`, and `web/tests/bellweather-surface.demo.ts` to accept optional `--world` / `--config`, read `player.credential` from the selected instance config (never stdout/argv), land directly on `/play`, and print the `/play` URL.
- Update `cmd/bellweather-surface-stack/{main,graphql,observer}.go` to derive GraphQL readiness from the active scene's resolved location via `world.LoadPackage`, emit non-secret `player_id` and `world_template` in the ready manifest, and make `mystery.case` diagnostics optional when `pkg.Mystery == nil`.
- Add unit tests (Go + Vitest) covering both `bellweather-maze` and `starter`, update `README.md` and `docs/runbooks/creator-surface.md`, and verify `task verify` and `task smoke:surface:preflight`.

## Track

`design`: adds Requirements across two capabilities (`openspec/specs/player-session-surface/spec.md` and `openspec/specs/runtime-composition/spec.md`) defining the guided local launcher and world-package-agnostic read-surface readiness contracts.

## Non-goals

- Upstream `SemEngine` substrate work (100% game-repo work across `cmd/bellweather-surface-stack/`, `web/`, `Taskfile.yml`, and docs; zero `SemEngine` asks).
- Changes to `internal/boot/`, `internal/world/`, `web/src/lib/server/deployment-config.ts`, or browser/server authentication boundaries.
- Windows native process-group support, automatic installation of Docker/Go/Node, session-wide LLM spend caps, or multi-world switching inside a running server.

## ADDED Requirements

### Requirement: A guided local launcher validates prerequisites, configures secrets safely, and requires spend consent
The repository SHALL provide one documented guided launcher (`task play` via
`web/tests/launch-play.mjs`) that checks Docker, Go, Node/npm, Playwright, and local ports with
actionable diagnostics, guides secret-safe `.env` key setup (`0600`, no echo/logs/argv), requires
explicit per-session spend consent before paid play, opens `/play`, and cleans up child process
groups on exit. Its `--check` and `--preflight` modes SHALL run deterministically with zero key or
spend.

#### Scenario: Action-free prerequisite check and preflight succeed without a provider key or spend
- **WHEN** a user runs the guided launcher in `--check` or `--preflight` mode with no `GEMINI_API_KEY`
  and no `SEMMACHINA_PAID_SMOKE` set
- **THEN** prerequisite checks validate POSIX host support, Docker daemon reachability, Go version,
  Node/npm and installed web dependencies, Playwright Chromium availability, and free loopback ports,
  and `--preflight` proves `/play` startup, login, world projection, sign-out, and full child-process
  teardown without invoking any model provider or prompting for spend consent

#### Scenario: Missing or unavailable prerequisites report actionable diagnostics without starting services
- **WHEN** Docker is unreachable, Go/Node/Playwright/web dependencies are missing, or a required
  loopback port (`4173`, `4181`, `43101`–`43103`) is occupied
- **THEN** the launcher fails closed before building or starting child processes and prints the
  specific failed prerequisite(s) with exact remediation commands

#### Scenario: Secret-safe local API key configuration avoids shell exports and never echoes secrets
- **WHEN** an interactive guided launch finds the selected instance config's required `api_key_env`
  absent from both the process environment and gitignored `.env`
- **THEN** the launcher prompts on the TTY with input echo suppressed, optionally writes or updates
  only that key in gitignored `.env` with mode `0600` (preserving unrelated lines) via atomic
  temp-file replacement, passes the key strictly through the stack child environment, and never
  writes the key to stdout, stderr, error messages, command-line arguments, or browser state

#### Scenario: Interactive paid launch requires explicit per-session spend consent and cleans up on exit
- **WHEN** a user starts an interactive paid guided launch
- **THEN** the launcher names the active world and model endpoint(s), discloses that submitted turns
  incur provider charges without a session spend cap, refuses launch (including in non-interactive
  shells or when `.env` sets `SEMMACHINA_PAID_SMOKE=1`) unless the user explicitly types `yes`,
  opens `/play` once readiness checks pass with zero actions submitted during startup, and cleans up
  every owned child process group and NATS container when the browser closes or on `SIGINT`/`SIGTERM`

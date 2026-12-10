## ADDED Requirements

### Requirement: A guided local launcher validates prerequisites, configures secrets safely, and requires spend consent
`task play` SHALL check for Node (printing install instructions if absent) and invoke guided play
mode in `web/tests/run-bellweather-surface.mjs` using one argument parser and supervisor. It SHALL
verify Docker, Go, npm/web dependencies, Playwright, and local ports with actionable fixes, guide
secret-safe `.env` setup from `.env.example`, validate and isolate only the selected config's keys,
require explicit spend consent before paid play, open `/play`, and clean up child groups on exit.

#### Scenario: Action-free prerequisite check and preflight succeed without a provider key or spend
- **WHEN** a user runs `--check` or action-free `--preflight` on Bellweather or `starter` (including
  a config declaring a non-Gemini `api_key_env` with `GEMINI_API_KEY` absent, or a valid
  organization other than `c360`) and with no `SEMMACHINA_PAID_SMOKE` set
- **THEN** both modes check prerequisites without a provider key or spend (POSIX host support,
  Docker daemon reachability, Go version, Node/npm and installed web dependencies, Playwright
  Chromium availability, and free loopback ports); check-only exits after reporting the result; on
  successful preflight, the runner starts the stack and runs the action-free browser journey on
  Bellweather and `starter` (passing the manifest-validated organization, platform, and namespace to
  the web server and presenter, preserving Bellweather's five-location assertions in their existing
  lane) verifying login, projection of the selected world's location, sign-out, and full teardown
  without invoking any model provider or prompting for spend consent

#### Scenario: Missing or unavailable prerequisites report actionable diagnostics without starting services
- **WHEN** `node` is absent when invoking `task play`, or Docker is unreachable, Go/npm/Playwright/web
  dependencies are missing, or a required loopback port (`4173`, `4181`, `43101`–`43103`) is occupied
- **THEN** on prerequisite failure, print the fix before building or starting services (lightweight
  read-only prerequisite probes such as `docker` or `go` are allowed) and exit non-zero

#### Scenario: Selected-config credentials are guided safely via .env and isolated from non-stack children
- **WHEN** guided play inspects the selected instance config's required `api_key_env` names
- **THEN** if any required key is missing it guides the user through configuring the ignored `.env`
  file from `.env.example` with safe file permissions (`0600`) without shell exports or exposing
  values and rerunning; when present at paid startup it validates only the selected config's required
  keys across both runner and stack, removes every selected key from build, surface, proxy, and
  browser child environments, and supplies the stack only the keys it needs

#### Scenario: Interactive paid launch requires explicit per-session spend consent and cleans up on exit
- **WHEN** a user starts an interactive paid guided play session
- **THEN** the runner names the active world and model endpoint(s), discloses that submitted turns
  incur provider charges without a session spend cap, refuses launch (including in non-interactive
  shells or when `.env` sets `SEMMACHINA_PAID_SMOKE=1`) unless the user explicitly types `yes`,
  opens `/play` in the headed browser with ephemeral sign-in and zero actions submitted during
  startup, and cleans up every owned child process group and NATS container on window close or
  `SIGINT`/`SIGTERM`

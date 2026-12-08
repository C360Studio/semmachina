# CI Draft/Concurrency/Merge-Check Guards and Contract Routing

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:ac4f29d36fc7

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Skip heavy checks on draft pull requests and cancel superseded runs.** Triggered whenever a
  pull request is pushed while still in draft or updated before an earlier run finishes. Draft
  pushes no longer burn full container and browser runners or post misleading green checks, while
  marking a pull request ready starts a fresh full run without cancelling an in-flight ready run.
- **Run a separate merge-readiness workflow with an awaiting-review probe.** Triggered when a
  pull request is opened, updated, marked ready, or edited. Draft and unreviewed pull requests
  skip the merge gate cleanly without red-check noise, and once a review is recorded the gate
  evaluates the pull request against the base branch policy and tool pin (changes to the workflow
  file itself remain governed by review because no separate gate-file check is installed).
- **Run harness parity and specification checks inside the specification job.** Triggered on
  every non-draft pull request and main-branch push. The existing specification job installs the
  pinned harness tool and checks multi-agent parity and specification hygiene against the pull
  request base instead of adding another top-level job.
- **Route base agent contracts to project contracts and fix stale harness defaults.** Triggered
  when an agent starts work or runs the local merge check. The local merge check defaults to the
  active required check name, base agent contracts point to the project-specific contracts, and
  guidance matches current payload registration, entity identity, and approval rules.

## Why

Issue #19 closes two operational gaps: (1) `.github/workflows/ci.yml` runs all 13 jobs on every
draft PR push without concurrency cancellation, skips `ateam doctor --check` and `ateam state
spec-check --base`, and lacks `.github/workflows/merge-check.yml`; (2) `Taskfile.yml`, base and
project agent contracts, `.agents/rules-index.md`, and `AGENTS.md` have four harness/contract
alignment gaps that break `task merge:check` out of the box or misroute launched agents.

## What Changes

- Update `.github/workflows/ci.yml` with `ready_for_review` trigger, concurrency guard, draft
  skip/rename across all jobs (preserving `CI Status Check`), and `ateam doctor --check` +
  `ateam state spec-check --base` inside the `spec` job.
- Add `.github/workflows/merge-check.yml` with `awaiting` probe and base-commit `ateam review
  gate` against `ATEAM_REQUIRED_CHECKS: "CI Status Check"`.
- Default `ATEAM_REQUIRED_CHECKS` in `Taskfile.yml`'s `merge:check` task; update
  `.agents/contracts/semmachina-developer.md`, `.agents/contracts/{developer,reviewer}.md`,
  `.agents/rules-index.md`, and `AGENTS.md` (keeping `< 24,000` bytes and matched rule rows).

## Track

`design`: modifies CI workflow gates (`.github/workflows/{ci,merge-check}.yml`), `Taskfile.yml`,
`AGENTS.md`, `.agents/rules-index.md`, and `.agents/contracts/*`, and adds a `ci-merge-gate`
capability requirement.

## Non-goals

- Game-repo CI and harness scope only; no SemEngine upstream ask is required.
- Modifying GitHub branch ruleset `28945354` (adding `Merge check` to ruleset is an owner choice
  after this workflow lands).
- Changing Go/frontend application logic, adding `scripts/gate-files.sh`, or enabling `ateam
  test-spec` before `C360Studio/ateam#350` resolves `web/` vs `ui/`.

## ADDED Requirements

### Requirement: CI draft-PR skip, concurrency guard, and harness verification
The primary CI workflow (`.github/workflows/ci.yml`) SHALL trigger on `ready_for_review` in
addition to `opened`, `synchronize`, and `reopened`, cancel superseded non-`ready_for_review` PR
runs without cancelling `main` pushes, skip and rename every job with `(draft, skipped)` on draft
pull requests while preserving the aggregate required check name `CI Status Check` on non-draft
runs, and run the pinned `ateam doctor --check` and `ateam state spec-check --base` checks.

#### Scenario: Draft pull request skips heavy jobs without registering CI Status Check
- **WHEN** a commit is pushed to a draft pull request targeting `main`
- **THEN** every CI job including the aggregate status check is skipped under a `(draft, skipped)`
  job name so GitHub does not record a passing `CI Status Check`

#### Scenario: Marking a draft pull request ready runs full CI and harness checks
- **WHEN** a draft pull request is marked ready for review
- **THEN** CI runs all jobs including `ateam doctor --check` and `ateam state spec-check --base`
  against the pull request base and reports the aggregate `CI Status Check`

### Requirement: Separate Merge check workflow with awaiting-review probe
The repository SHALL provide `.github/workflows/merge-check.yml` triggered on `pull_request`
events targeting `main` (including `edited`) with non-cancelling per-PR concurrency, evaluating
from the pull request base commit (`base.sha`) so the PR cannot weaken its own gate, skipping
under `(draft, skipped)` on drafts and `(awaiting review record, skipped)` while the `awaiting`
probe reports no review record yet, and running `ateam review gate` against `CI Status Check` once
reviewable.

#### Scenario: Unreviewed ready pull request skips Merge check without failing
- **WHEN** a ready code pull request has no `reviewed-by:` line and no prior passing `Merge check`
  at head
- **THEN** the `awaiting` probe outputs `awaiting=true` and `Merge check` is skipped under
  `Merge check (awaiting review record, skipped)`

#### Scenario: Reviewed pull request evaluates review gate from base commit
- **WHEN** a reviewer posts a valid review record and updates the pull request description with
  `reviewed-by:`
- **THEN** `merge-check.yml` runs `ateam review gate` from `base.sha` with
  `ATEAM_REQUIRED_CHECKS` set to `CI Status Check`

### Requirement: Local merge-check default and agent contract routing
`Taskfile.yml`'s `merge:check` SHALL default `ATEAM_REQUIRED_CHECKS` to `CI Status Check`. Base
contracts `.agents/contracts/{developer,reviewer}.md` SHALL route to
`semmachina-{developer,reviewer}.md` while keeping `ateam` paragraphs verbatim. Project docs
(`semmachina-developer.md`, `.agents/rules-index.md`, `AGENTS.md`) SHALL reflect
`RegisterPayloads(reg)`, deferred `test-spec`, ADR-102 IDs, and `Judged-by:` approval bindings.

#### Scenario: Local merge check succeeds without inline environment overrides
- **WHEN** a developer runs `task merge:check -- <merged-pr>` with no `ATEAM_REQUIRED_CHECKS`
  environment variable set
- **THEN** the task defaults `ATEAM_REQUIRED_CHECKS` to `CI Status Check` and evaluates the pull
  request cleanly

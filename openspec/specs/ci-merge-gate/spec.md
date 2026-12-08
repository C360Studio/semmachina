# ci-merge-gate Specification

## Purpose

Defines SemMachina's CI draft-PR/concurrency guards, separate `Merge check` review-attestation
workflow, local `task merge:check` defaults, and agent contract routing parity.

## Requirements

### Requirement: CI draft-PR skip, concurrency guard, and harness verification
`.github/workflows/ci.yml` SHALL trigger on `ready_for_review`, cancel superseded
non-`ready_for_review` PR runs in a per-PR group while giving each `main` push a unique
concurrency group (`github.run_id`), skip draft PR jobs under a conditional name expression so
`CI Status Check` is never published on drafts, and run pinned `ateam doctor --check` and `ateam
state spec-check --base`.

#### Scenario: Draft pull request skips heavy jobs without registering CI Status Check
- **WHEN** a commit is pushed to a draft pull request targeting `main`
- **THEN** every CI job including the aggregate status check concludes `skipped` under a
  non-matching conditional job name (GitHub leaves skipped-job name expressions unevaluated) and
  no check run named `CI Status Check` is published

#### Scenario: Concurrent pushes to main never evict a pending run
- **WHEN** three commits are pushed to `main` in rapid succession while the first run is active
- **THEN** each `main` push receives a distinct concurrency group (`github.run_id`) so none of
  the three runs cancels or evicts another

#### Scenario: Marking a draft pull request ready runs full CI and harness checks
- **WHEN** a draft pull request is marked ready for review
- **THEN** CI runs all jobs including `ateam doctor --check` and `ateam state spec-check --base`
  against the pull request base and reports the aggregate `CI Status Check`

### Requirement: Separate Merge check workflow with awaiting-review probe
`.github/workflows/merge-check.yml` SHALL trigger on `main`-targeted `pull_request` events
(including `edited`) with non-cancelling per-PR concurrency, check out `base.sha` for target
policy and `ateam` pin inputs (workflow edits run from the PR merge ref and remain review-governed
until a gate-file check exists), skip `merge-check` under a conditional name on drafts or
`awaiting=true`, and run `ateam review gate` against `CI Status Check` once reviewable.

#### Scenario: Unreviewed ready pull request skips Merge check without failing
- **WHEN** a ready code pull request has no `reviewed-by:` line and no prior passing `Merge check`
  at head
- **THEN** the `awaiting` probe outputs `awaiting=true` and `merge-check` concludes `skipped`
  under a non-matching conditional job name without publishing a `Merge check` check run

#### Scenario: Reviewed pull request evaluates review gate with base-branch policy and pin
- **WHEN** a reviewer posts a valid review record and updates the pull request description with
  `reviewed-by:`
- **THEN** `merge-check.yml` runs `ateam review gate` using the base commit's review policy and
  `ateam` pin with `ATEAM_REQUIRED_CHECKS` set to `CI Status Check`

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

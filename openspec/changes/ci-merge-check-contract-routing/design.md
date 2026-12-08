# Design: CI Draft/Concurrency/Merge-Check Guards and Contract Routing

## Context

Verified in this session against the worktree at `origin/main` (`85625da7`) and upstream
`C360Studio/semengine` / `C360Studio/ateam` workflows:

- `.github/workflows/ci.yml:3-7` triggers on `pull_request: branches: [main]` (omitting `ready_for_review`), has no `concurrency:`, and runs all 8 jobs (13 runs with `go_test` matrix) on drafts.
- `.github/workflows/ci.yml:234-255` (`spec`) runs `check-openspec.sh` only; it does not install pinned `ateam` (`.agents/ateam.json:3` `v0.4.16`), fetch full history, or run `ateam doctor --check` / `spec-check --base`.
- `.github/workflows/ci.yml:355-386` defines aggregate `CI Status Check` (required by `main` ruleset `28945354`).
- `.github/workflows/merge-check.yml` is absent; `semengine`/`ateam` use an `awaiting` probe (`ateam review gate --awaiting`) and base-commit checkout (`ref: ${{ github.event.pull_request.base.sha }}`).
- `Taskfile.yml:64-68` runs `scripts/ateam review gate` without defaulting `ATEAM_REQUIRED_CHECKS` to `"CI Status Check"`.
- `.agents/contracts/semmachina-developer.md:83-84` cites retired `init()` payload registration, contradicting `.agents/contracts/semmachina-reviewer.md:123-128` (`RegisterPayloads(reg)`).
- `.agents/contracts/{developer.md:1-23,reviewer.md:1-32}` lack a trailing pointer to `semmachina-{developer,reviewer}.md`.
- `.agents/rules-index.md:23` lists `scripts/ateam test-spec` as active though `Taskfile.yml:37` defers it (`web/` vs `ui/`, `C360Studio/ateam#350`).
- `AGENTS.md:22,103` (15,807 bytes, < 24,000 limit) omits ADR-102 IDs (`org.platform.world_ns.domain.type.instance`) and `Judged-by:` under `hold_my_beer: true` (`.agents/review-policy.json:60`). `scripts/gate-files.sh` is absent.

## Goals / Non-Goals

- **Goals:** Eliminate draft-PR runner waste and superseded-run collisions in `ci.yml`; enforce
  `ateam doctor --check` and `ateam state spec-check --base` in CI; add `merge-check.yml` with
  non-spammy awaiting-review skip; make `task merge:check -- <pr>` work out of the box; align
  contract routing, payload registration wording, `rules-index.md`, and `AGENTS.md`.
- **Non-Goals:** Changing GitHub ruleset `28945354`; adding `scripts/gate-files.sh` or
  `scripts/merge-check.sh`; modifying Go/web source or enabling `ateam test-spec`.

## Decisions

### D1. Draft PR skip, rename, and concurrency guard in `ci.yml`
- **Option A (Recommended):** Add `types: [opened, synchronize, reopened, ready_for_review]` under
  `pull_request: branches: [main]`, use `concurrency.group` keyed by PR number on `pull_request`
  and `github.run_id` on `push` (so 3+ `main` pushes never evict a pending `main` run) with
  `cancel-in-progress: ${{ github.event_name == 'pull_request' && github.event.action != 'ready_for_review' }}`,
  and guard every job with `if: github.event_name != 'pull_request' || !github.event.pull_request.draft`
  (with `always() && (...)` on `test_union` and `status-check`) plus a conditional `name:` so
  skipped draft jobs never publish `CI Status Check` (GitHub leaves skipped-job `name:` expressions
  unevaluated, keeping the required context absent).
  - *Cost:* Minimal edits inside `.github/workflows/ci.yml`; preserves `CI Status Check` name.
  - *Blast radius:* Draft PRs skip heavy runs without registering `CI Status Check`; ready PRs and
    `main` pushes run unchanged without pending-push eviction.
  - *Forecloses:* Nothing; matches `ateam` and `semengine` semantics while protecting `main` bursts.
- **Option B:** Leave `ci.yml` unguarded and rely on manual cancellation.
  - *Cost:* Continued 13-job waste on every draft commit. *Forecloses:* Fast draft iteration.
- **Adopter seam:** Any new job added to `ci.yml` must copy the draft `if:` and conditional `name:`
  pattern and be wired into `status-check`; omitting it will run on drafts or break the gate.

### D2. Dedicated `merge-check.yml` workflow with `awaiting` probe
- **Option A (Recommended):** Add `.github/workflows/merge-check.yml` triggered on `pull_request`
  (`branches: [main]`, `types: [opened, synchronize, reopened, ready_for_review, edited]`) with
  `cancel-in-progress: false` (active run finishes uncancelled; bursts of newer events collapse to
  the latest pending run, which reads live forge state), an `awaiting` probe (`ateam review gate
  --awaiting "$PR_NUMBER"`, `checks: read`, `base.sha` checkout), and a `merge-check` job that
  skips under a conditional `name:` (never publishing `Merge check`) on drafts or `awaiting=true`,
  otherwise runs `ateam review gate "$PR_NUMBER"` from `base.sha` with `ATEAM_REQUIRED_CHECKS:
  "CI Status Check"`. Checking out `base.sha` protects the policy and `ateam` pin inputs; because
  `pull_request` executes the workflow file from the PR merge ref and `scripts/gate-files.sh` is
  absent, edits to `merge-check.yml` itself remain governed by review.
  - *Cost:* One focused workflow file (~100 lines); avoids chicken-and-egg failure before ruleset
    `28945354` optionally adds `Merge check`.
  - *Blast radius:* Informational until added to ruleset; zero red-check spam while awaiting review.
  - *Forecloses:* Nothing; adopting `Gate files` or adding `Merge check` to ruleset `28945354` are
    independent follow-ups.
- **Option B:** Run `ateam review gate` inside `ci.yml`, or switch to `pull_request_target`.
  - *Cost:* `ci.yml` reruns full CI on PR body `edited`; `pull_request_target` complicates head
    check attachment and security boundary without `Gate files`.
  - *Forecloses:* Clean separation of build verification from review attestation.
- **Adopter seam:** Reviewers must edit the PR description to add `reviewed-by:` after posting
  their record comment; `edited` re-triggers `merge-check.yml` without rerunning `ci.yml`.

### D3. Place `ateam doctor --check` and `spec-check --base` inside `spec` job
- **Option A (Recommended):** Extend `spec` (`ci.yml:234-255`) with `fetch-depth: 0`, `setup-go`,
  pinned `ateam` install (`GOTOOLCHAIN: auto`, version from `.agents/ateam.json`), `ateam doctor
  --check`, and `ateam state spec-check --base "origin/$PR_BASE_REF"` on PRs (plain `spec-check`
  on `main` pushes).
  - *Cost:* Reuses existing fast job (~1 min); no new job or `needs:` wiring in `status-check`.
  - *Blast radius:* `CI Status Check` automatically enforces `ateam` parity and spec hygiene.
  - *Forecloses:* Nothing.
- **Option B:** Add a separate `ateam` job to `ci.yml`.
  - *Cost:* Extra runner startup + `status-check` matrix churn. *Forecloses:* Single spec/harness job.
- **Adopter seam:** Bumping `ateam_version` in `.agents/ateam.json` automatically updates CI.

### D4. Local `merge:check` default and contract/rule documentation routing
- **Option A (Recommended):** Default `ATEAM_REQUIRED_CHECKS="${ATEAM_REQUIRED_CHECKS:-CI Status Check}"`
  in `Taskfile.yml:68`; update `.agents/contracts/semmachina-developer.md:83-84` to
  `RegisterPayloads(reg)` + explicit binary bootstrap; append a 1-line pointer paragraph to
  `.agents/contracts/{developer,reviewer}.md` (keeping all `ateam`-generated paragraphs verbatim);
  update `.agents/rules-index.md:23` (`test-spec` deferred via `Taskfile.yml` / `ateam#350`) and
  `AGENTS.md:22,103` (ADR-102 target ID layout alongside transitional layout, plus `Judged-by:`
  under `hold_my_beer: true`).
  - *Cost:* Small, surgical edits; zero new scripts or dependencies.
  - *Blast radius:* `task merge:check -- <pr>` works out of the box; launched agents reliably find
    SemMachina contracts; `ateam doctor --check` stays green.
  - *Forecloses:* Nothing.
- **Option B:** Keep `ATEAM_REQUIRED_CHECKS` unset and leave base contracts untouched.
  - *Cost:* Every local `task merge:check` fails without manual env vars; agents miss project pins.
  - *Forecloses:* Frictionless local verification and contract discovery.
- **Adopter seam:** Future `ateam init --update` runs must preserve the trailing 1-line pointer
  paragraph in `.agents/contracts/{developer,reviewer}.md`; `ateam doctor --check` validates parity.

## Risks / Trade-offs

- **Draft-to-ready race on GitHub:** Pushing and running `gh pr ready` within ~1 second can leave
  draft-skipped runs at head; mitigated by `developer.md:13` recovery (`gh pr ready --undo` + retry).
- **Base-commit bootstrap:** On this PR itself, `merge-check.yml` checks out `base.sha` (which
  already has `.agents/ateam.json` at `v0.4.16` and `.agents/review-policy.json`), so `awaiting`
  and `merge-check` work immediately on first run.

## Migration Plan

1. Update `.github/workflows/ci.yml` and add `.github/workflows/merge-check.yml`.
2. Update `Taskfile.yml`, `.agents/contracts/{developer,reviewer,semmachina-developer}.md`,
   `.agents/rules-index.md`, and `AGENTS.md`.
3. Run `task verify` and `task merge:check -- 17`; verify draft-skip and ready-run behavior on PR.
4. Archive this change in a docs-only commit after approving review record.

## Open Questions

- None blocking beyond D1–D4 (each recommended option is accepted by approving `proposal.md`).

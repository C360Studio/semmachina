## 1. Approval

- [ ] 1.1 Hold: OPEN-Q proposal awaits owner approval

## 2. CI Guards and Merge Check Workflow

- [ ] 2.1 Align `.github/workflows/ci.yml` (`.github/workflows/ci.yml:3-7,38-386`) with `ateam` & `semengine` guards: add `types: [opened, synchronize, reopened, ready_for_review]` under `pull_request`, add top-level `concurrency:` (`group: ci-${{ github.workflow }}-${{ github.ref }}`, `cancel-in-progress: ${{ github.event_name == 'pull_request' && github.event.action != 'ready_for_review' }}`), skip and rename every job on draft PRs (`(draft, skipped)`, keeping `always() && ...` on `test_union` and `status-check` and preserving `CI Status Check`), and extend `spec` (`ci.yml:234-255`) with `fetch-depth: 0`, `setup-go`, pinned `ateam` install from `.agents/ateam.json` (`GOTOOLCHAIN: auto`), `ateam doctor --check`, and `ateam state spec-check --base "origin/$PR_BASE_REF"` on PRs. Acceptance: YAML syntax is valid; draft PR runs show `(draft, skipped)` jobs; ready PR runs pass `CI Status Check`.
- [ ] 2.2 Add `.github/workflows/merge-check.yml` modeled on `C360Studio/semengine` & `C360Studio/ateam`: trigger on `pull_request` (`branches: [main]`, `types: [opened, synchronize, reopened, ready_for_review, edited]`), `concurrency: group: merge-check-${{ github.event.pull_request.number }}`, `cancel-in-progress: false`, `awaiting` probe (`ateam review gate --awaiting "$PR_NUMBER"`, `checks: read`, base-commit checkout), and `merge-check` job that skips/renames on drafts or `awaiting=true`, otherwise runs `ateam review gate "$PR_NUMBER"` from `base.sha` with `ATEAM_REQUIRED_CHECKS: "CI Status Check"`. Acceptance: draft PR shows `Merge check (draft, skipped)`; unreviewed ready PR shows `Merge check (awaiting review record, skipped)`; reviewed PR runs `Merge check`.

## 3. Harness & Contract Routing Gaps

- [ ] 3.1 Default `ATEAM_REQUIRED_CHECKS` to `"CI Status Check"` in `Taskfile.yml:64-68` (`merge:check` task). Acceptance: `task merge:check -- 17` exits 0 with zero inline env overrides.
- [ ] 3.2 Replace stale `init()` payload wording in `.agents/contracts/semmachina-developer.md:83-84` with `RegisterPayloads(reg)` + explicit binary bootstrap (matching `.agents/contracts/semmachina-reviewer.md:123-128`), and append a 1-line repository pointer paragraph at the end of `.agents/contracts/developer.md:23` and `.agents/contracts/reviewer.md:32` (preserving all `ateam`-generated paragraphs verbatim). Acceptance: `task ateam:doctor` passes cleanly and both base contracts route to `semmachina-{developer,reviewer}.md`.
- [ ] 3.3 Update `.agents/rules-index.md:23` (`test-spec` deferred via `Taskfile.yml` shortcut / `C360Studio/ateam#350`) and `AGENTS.md:22,103` (note ADR-102 target ID layout `org.platform.world_ns.domain.type.instance` alongside transitional layout, and `Approved-by:` / `Judged-by:` digest binding under `hold_my_beer: true`). Acceptance: `task ateam:doctor` confirms `AGENTS.md` < 24,000 bytes and matched rule row counts with `.agents/rules-index.md`.

## 4. Verify & Close

- [ ] 4.1 Run `task verify` (`ateam:doctor`, `lint`, `build`, `spec:check`, `test:unit`, `frontend:test`) and `task merge:check -- 17` with zero inline env overrides, then verify PR checks after marking ready.
- [ ] 4.2 Archive `openspec/changes/ci-merge-check-contract-routing` to `openspec/changes/archive/<date>-ci-merge-check-contract-routing/` in one docs-only commit after approving review record.

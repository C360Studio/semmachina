# Tasks — Persona Dispatch Candidate-Bucket Compatibility Decision

## 1. Proposal & Design Approval

- [ ] 1.1 Hold: OPEN-Q proposal awaits owner approval — obtain owner/judge ruling on D1 / OQ1 (`openspec/changes/persona-dispatch-candidate-migration/proposal.md` and `design.md`) at the `ateam state spec-queue` digest before editing repository files; acceptance: `Approved-by:` or `Judged-by:` recorded at the matching digest and this hold removed.

## 2. Execution (Option A — Recommended)

- [ ] 2.1 Premise: `docs/runbooks/semengine-cutover.md:12-25, 41-54, 68-74` omits `PERSONA_DISPATCH_<world_ns>` while `internal/persona/dispatch.go:29-48, 463-586` uses uniform 64-hex `sha256(taskID)` keys and `ObjectStore` spills (and `git log -S PERSONA_DISPATCH_` confirms no prior merged `main` commit created the bucket). Update `docs/runbooks/semengine-cutover.md` to record `PERSONA_DISPATCH_<world_ns>` in the release contract and bounded persona runtime notes and state that unmerged pre-PR-#39 candidate buckets are unsupported and must be drained or deleted before starting merged `main` (leaving `internal/persona/dispatch.go` untouched unless Option B or C is ruled in Task 1.1); acceptance: `task verify` passes with zero warnings and zero `internal/persona/` diff under Option A.
- [ ] 2.2 Premise: `openspec/changes/persona-dispatch-candidate-migration/` must be archived in one docs-only commit after approving independent review before merging (`AGENTS.md`, `.agents/protocol.md` § 2 step 5). Move the change to `openspec/changes/archive/<date>-persona-dispatch-candidate-migration/` with all tasks ticked; acceptance: `task spec:check` passes with `archived tasks: ok`.

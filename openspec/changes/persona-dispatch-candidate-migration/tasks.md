# Tasks — Persona Dispatch Candidate-Bucket Compatibility Decision

## 1. Proposal & Design Approval

- [x] 1.1 Obtain owner/judge proposal approval on `openspec/changes/persona-dispatch-candidate-migration/proposal.md` and `design.md` (with OQ1 resolved to Option A per PR #42 `#issuecomment-7607723501`) at the `ateam state spec-queue` digest before editing repository files; acceptance: `Approved-by:` or `Judged-by:` recorded at the matching digest and this hold removed.

## 2. Execution (Option A)

- [ ] 2.1 Premise: `docs/runbooks/semengine-cutover.md:12-25, 41-54, 68-74` omits `PERSONA_DISPATCH_<world_ns>` while `internal/persona/dispatch.go:29-48, 463-586` uses uniform 64-hex `sha256(taskID)` keys and `ObjectStore` spills (and `git log -S PERSONA_DISPATCH_` confirms no prior merged `main` commit created the bucket). Update `docs/runbooks/semengine-cutover.md` to record `PERSONA_DISPATCH_<world_ns>` in the release contract and bounded persona runtime notes, require preserving it on ordinary merged-world restarts and preserving unexpected retained state for investigation, and specify that for a known pre-Option-2 PR #39 candidate world operators must stop new work and finish outstanding deliveries on the matching candidate before retiring its bucket or discard the disposable world and start on fresh storage (never deleting only the reservation bucket while retaining replayable tasks, which can cause a second provider POST), leaving `internal/persona/dispatch.go` untouched; acceptance: `task verify` passes with zero warnings and zero `internal/persona/` diff.
- [ ] 2.2 Premise: `openspec/changes/persona-dispatch-candidate-migration/` must be archived in one docs-only commit after approving independent review before merging (`AGENTS.md`, `.agents/protocol.md` § 2 step 5). Move the change to `openspec/changes/archive/<date>-persona-dispatch-candidate-migration/` with all tasks ticked; acceptance: `task spec:check` passes with `archived tasks: ok`.

## 1. Canonical Truth Protection & Upstream SemEngine Split

- [ ] 1.1 Approve proposal and design covering D1–D4 (`openspec/changes/mystery-companion-hardening/proposal.md:1-40`, `design.md:1-54`); acceptance: `Approved-by:` carries the `spec:queue` digest and `task spec:check` passes.
  - Hold: OPEN-Q proposal awaits owner approval
- [ ] 1.2 Prove all four immutable predicates (`internal/vocabulary/registration.go:54-66`) are excluded from every declared contract in `internal/projectioncontract/contracts.go:72-115` and refused against real `SemEngine` `graph-ingest` (`internal/graphio/store_integration_test.go:209-278`); acceptance: unit + real-ingest integration tests cover all four predicates with original values intact.
- [ ] 1.3 File one upstream `SemEngine` issue for `vocabulary` + `processor/graph-ingest` write-seam protected-predicate enforcement (verified absent in `semengine@v0.1.0-alpha.16` `vocabulary/registry.go:102-328`, `processor/graph-ingest/canonical_mutations.go:155-392`, `entity_writes.go:165-301`) and link it in `openspec/project.md`; acceptance: upstream issue URL recorded with zero local substrate workaround (Rule M6).

## 2. Revision-Fenced Knowledge-Driven Hint Reset

- [ ] 2.1 Add failing tests covering new companion grant, duplicate runtime grant, imported-seed duplicate, rejected grant, stale older-revision delivery, wrong-actor grant, crash-after-grant recovery, and concurrent `MutationRevisionConflict` (`internal/companion/authority.go:247-305`, `internal/knowledge/granter.go:146-215`); acceptance: tests fail on unmodified code before wiring.
- [ ] 2.2 Add `companion.bond.hint-reset-revision` to `internal/vocabulary/` and `projectioncontract.CompanionBondHint` (`internal/projectioncontract/contracts.go:104-105`), update `companion.Authority` to read via `GetEntityExact` and reconcile via `ReconcileAt` in both `AdvanceHint` and `ResetHintForKnowledge`, and wire `knowledge.Granter` + `internal/boot/engine.go:750-772` to invoke conditional reset before writing `turn.knowledge.ref`; acceptance: all 2.1 tests plus real-ingest integration tests pass with `ateam mutate` detection proof.

## 3. Crash-Safe Persona Dispatch Fencing

- [ ] 3.1 Add failing tests covering every companion crash window (after task delivery, after durable claim before provider call, mid-flight request replay with reused `InitialRequestID`, after response before spend flush, after spend flush before tool commit, after tool commit before `AGENT` ack, and conflicting task digest) against `internal/persona/runner.go:370-570` and `internal/modelwire/client.go:209-224`; acceptance: tests fail on unmodified code before implementation.
- [ ] 3.2 Implement world-scoped NATS KV dispatch journal (`PERSONA_DISPATCH_<world_ns>`, matching `internal/persona/store.go:125-131`), deterministic `InitialRequestID` + `Idempotency-Key`/`X-Request-Id` header in `internal/modelwire`, deterministic spend `MsgID`s (`internal/persona/runner.go:825-829`), fail-closed wiring in `internal/boot/engine.go:702-723`, and delete the in-memory `// shortcut:` at `internal/persona/runner.go:68`; acceptance: all 3.1 unit + real-broker crash tests pass, `ateam state debt` drops the removed shortcut, and `ateam mutate` confirms detection.

## 4. Bellweather Starter Readiness Rehearsal & Docs

- [ ] 4.1 Execute the token-free workstation starter readiness rehearsal on `SemEngine v0.1.0-alpha.16` (`task play -- --check`, `task smoke:surface:preflight`, and `task default` per `Taskfile.yml:24-33, 257-279`) and record closed, secret-safe evidence in `docs/smoke-results/<date>-bellweather-semengine-starter-readiness.md`; acceptance: all commands exit 0 with clean teardown and zero secrets/billing data recorded.
- [ ] 4.2 Update `README.md:38-103` and `docs/runbooks/creator-surface.md:24-50, 250-271` to link the `SemEngine v0.1.0-alpha.16` starter readiness record and reflect the resolved hardening posture; acceptance: links resolve and docs match verified commands.

## 5. Quality Gates & Archive

- [ ] 5.1 Run `task verify` and `task default` (including `smoke:surface:isolation` and all five Docker real-infrastructure Go lanes) and confirm independent cross-provider review passes; acceptance: full CI gate green and approving commit-bound review record posted.
- [ ] 5.2 Archive `openspec/changes/mystery-companion-hardening/` to `openspec/changes/archive/<date>-mystery-companion-hardening/` in one docs-only commit after review approval; acceptance: `task spec:check` passes with every task ticked.

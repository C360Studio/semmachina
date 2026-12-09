## 1. Approval

- [ ] 1.1 Approve `proposal.md`, `design.md`, and `specs/{turn-sequencing,campaign-ledger}/spec.md` at the current `spec:queue` digest. Hold: OPEN-Q proposal awaits owner approval

## 2. Bounded Consumer Redelivery (D1)

- [ ] 2.1 Set a finite default `MaxDeliver` (`DefaultMaxDeliver = 10`, with test option override) on `LoopFailureWatcher.ConsumerConfig()` (`internal/stage/loopfailure.go:284-294`) and `ledger.ConsumerConfig()` (`internal/ledger/stream.go:120-130`). Acceptance: unit tests (`internal/stage/loopfailure_test.go:365`, `internal/ledger/stream_test.go:115`) and a real-NATS integration test prove redeliveries stop at `MaxDeliver` rather than looping forever; `task mutate:check` reports `detection`.

## 3. Live Stalled-Turn Detection (D2)

- [ ] 3.1 Add per-phase `SemEngine` `deadline` + `on_deadline` operational rules in `internal/rulepack` (keeping `turn-sequencing.json` deadline-free per `internal/rulepack/pack.go:122`) publishing `semmachina.turn.stalled` onto `TURN_STAGES` (`internal/rulepack/subjects.go:25-61`, `internal/rulepack/config.go:28-91`), with configurable duration defaulting to `5m`. Acceptance: rule-pack unit tests verify every non-terminal phase has a valid deadline rule, `on_deadline` publishes `semmachina.turn.stalled`, and terminal phases are excluded.
- [ ] 3.2 Expose single-turn reconciliation on `resume.Reconciler` (`internal/resume/reconcile.go:345-474`) and bind a durable `semmachina.turn.stalled` consumer in `internal/boot/engine.go:833-865` (after `StepResume` and `StepStages`) that checks live `WorkQueues.Pending` and re-triggers within `MaxAttempts` or fails with `FailureTurnStranded`. Acceptance: real-NATS integration tests prove a turn stalled while the process stays up is detected and recovered/abandoned after its deadline without restarting, while a turn with queued work is left alone; `task mutate:check` reports `detection`.

## 4. Wrong-Accusation Caseflow Intent (D3)

- [ ] 4.1 Document the intentional `accusation`-retention rule (`openspec/specs/mystery-case/spec.md:62-63,93-97`) in `internal/rulepack/caseflow.go:23-28` and `internal/caseflow/caseflow.go:48-54`, and add a regression test proving a wrong accusation remains in `accusation` and a subsequent correct accusation advances to `denouement` (or implement Option B if ruled by owner). Acceptance: unit/pipeline tests pass with attached `// spec:` citations.

## 5. Turn Loop, Timing, and Cap Graph Facts (D4 & D5)

- [ ] 5.1 Declare `turn.loop.id`, `turn.loop.iterations`, `turn.loop.cap`, `turn.time.started`, `turn.time.ended`, and `turn.resume.cap` in `internal/vocabulary/predicates.go:26-131,392-484` and register their projection groups in `internal/projectioncontract/contracts.go:85-96`. Acceptance: `internal/vocabulary` closure/CorePack bijection tests and `internal/projectioncontract` tests pass.
- [ ] 5.2 Project `turn.time.started` on `accepted` birth and `turn.time.ended` on terminal `complete`/`failed` transitions in `internal/payload/turnstate.go:41-213` and `internal/turn/recorder.go:325-348,681-738`; project `turn.loop.{id,iterations,cap}` on persona loop failures in `internal/persona/failure.go:107-222` and `internal/stage/loopfailure.go:439-481`; project `turn.resume.cap` alongside `turn.resume.attempts` in `internal/payload/turnresume.go:89-155` and `internal/resume/reconcile.go:680-690`. Acceptance: unit and real-NATS integration tests verify all six predicates land on `ENTITY_STATES` as rule-matchable scalars and `task mutate:check` reports `detection`.

## 6. Verify & Close

- [ ] 6.1 Run `task verify`, `task mutate:check` on new guards, and `task default` (including Docker real-infrastructure lanes) with zero skips.
- [ ] 6.2 Archive `openspec/changes/turn-bounds-stalls` to `openspec/changes/archive/<date>-turn-bounds-stalls/` in one docs-only commit after approving review record and before arming auto-merge.

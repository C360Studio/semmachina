## 1. Approval

- [ ] 1.1 Approve `proposal.md`, `design.md`, and `specs/{turn-sequencing,campaign-ledger}/spec.md` at the current `spec:queue` digest. Hold: OPEN-Q proposal awaits owner approval

## 2. Bounded Consumer Redelivery (D1)

- [ ] 2.1 Set `MaxDeliver` to `10` total deliveries (`DefaultMaxDeliver = 10`, no test-only config options) on `LoopFailureWatcher.ConsumerConfig()` (`internal/stage/loopfailure.go:284-294`) and `ledger.ConsumerConfig()` (`internal/ledger/stream.go:120-130`), including updating existing durables on rebind via `CreateOrUpdateConsumer`. Acceptance: unit tests (`internal/stage/loopfailure_test.go:365`, `internal/ledger/stream_test.go:115`) and real-NATS integration tests exercising production configs with prompt negative acknowledgements (including rebinding a pre-existing unlimited durable) prove redeliveries stop at 10 total deliveries; `task mutate:check` reports `detection`.

## 3. Live Stalled-Turn Detection & Same-Phase Revisit (D2)

- [ ] 3.1 Add per-phase `5m` operational `SemEngine` `deadline` + `on_deadline` rules in `internal/rulepack` (keeping `turn-sequencing.json` deadline-free per `internal/rulepack/pack.go:122`) publishing `semmachina.turn.stalled.<phase>` onto `TURN_STAGES` (`internal/rulepack/subjects.go:25-61`, `internal/rulepack/config.go:28-91`), with timing overrides kept local to test fixtures. Acceptance: rule-pack unit tests verify every non-terminal phase has a `5m` deadline rule publishing its phase-scoped stall subject and terminal phases are excluded.
- [ ] 3.2 Expose `ReconcileTurn(ctx, turnEntityID, expectedPhase)` on `resume.Reconciler` (`internal/resume/reconcile.go:345-474`) and bind a durable `semmachina.turn.stalled.*` consumer in `internal/boot/engine.go:833-865` (after `StepResume` and `StepStages`) using `DelayedDeliveryRetry` while the same phase persists. Acceptance: real-NATS integration tests with the server continuously up prove (a) stale phase notifications (including post-completion) ack harmlessly, (b) queued work is left alone and duplicate checks spend zero attempts and spawn zero tasks, (c) a failed queue read retries without treating work as absent, and (d) same-phase revisits cover pending-work wait, finished-stage artifact sighting, and re-trigger-then-re-stall through `MaxAttempts` to `turn-stranded`; `task mutate:check` reports `detection`.

## 4. Wrong-Accusation Caseflow Intent (D3)

- [ ] 4.1 Document the intentional `accusation`-retention rule (`openspec/specs/mystery-case/spec.md:62-63,93-97`) beside the transition logic in `internal/rulepack/caseflow.go:23-28` and `internal/caseflow/caseflow.go:48-54`, and add a regression test exercising two successive player accusations against the same case (wrong accusation reveals no partial answer and keeps phase `accusation`; subsequent correct accusation advances to `denouement`). Acceptance: tests pass with attached `// spec:` citations.

## 5. Turn Loop, Timing, and Cap Graph Facts (D4 & D5)

- [ ] 5.1 Declare `turn.loop.id`, `turn.loop.iterations`, `turn.loop.cap`, `turn.time.started`, `turn.time.ended`, and `turn.resume.cap` in `internal/vocabulary/predicates.go:26-131,392-484` and register their projection groups in `internal/projectioncontract/contracts.go:85-96`. Acceptance: `internal/vocabulary` closure/CorePack bijection tests and `internal/projectioncontract` tests pass.
- [ ] 5.2 Project `turn.time.started` (RFC3339Nano from `r.now().UTC()`) in `TurnBirthContract` (preserved across later phase writes) and `turn.time.ended` in `phase-state` on first terminal transition (preserved across declined duplicate terminal deliveries) in `internal/payload/turnstate.go:41-213` and `internal/turn/recorder.go:325-348,681-738`; carry `turn.loop.id`, `turn.loop.iterations` (including `0`), and `turn.loop.cap` (`Spec.MaxIterations`) through the shared failure path (`internal/persona/failure.go:107-262`, `Recorder.FailLoop`, including when detail storage refuses) into `phase-state`; project `turn.resume.cap` alongside `turn.resume.attempts` in `internal/payload/turnresume.go:89-155` and `internal/resume/reconcile.go:680-690`. Acceptance: unit and real-NATS integration tests verify all six predicates (including `0` iterations, detail-store failure, birth-time preservation, and duplicate terminal delivery) and `task mutate:check` reports `detection`.

## 6. Verify & Close

- [ ] 6.1 Run `task verify`, `task mutate:check` on new guards, and `task default` (including Docker real-infrastructure lanes) with zero skips.
- [ ] 6.2 Archive `openspec/changes/turn-bounds-stalls` to `openspec/changes/archive/<date>-turn-bounds-stalls/` in one docs-only commit after approving review record and before arming auto-merge.

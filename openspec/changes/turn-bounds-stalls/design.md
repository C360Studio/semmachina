# Design: Bound Turn Redelivery, Detect Stalled Turns Live, Clarify Wrong Accusations, and Record Turn Loop & Timing Facts

## Context

Verified in this session at `6fce17b` and `semengine@v0.1.0-alpha.15` in `GOMODCACHE`:

- `semengine@v0.1.0-alpha.15/natsclient/stream.go:37-38,797,889-891`: `StreamConsumerConfig.MaxDeliver == 0` leaves `consumerCfg.MaxDeliver` unset (unlimited); `ConsumeInternalStreamWithConfig` calls `stream.CreateOrUpdateConsumer`, which updates `MaxDeliver` on an existing durable when rebound.
- `internal/stage/loopfailure.go:284-294` and `internal/ledger/stream.go:120-130`: both set `MaxDeliver: 0`; unit tests `internal/stage/loopfailure_test.go:365` and `internal/ledger/stream_test.go:115` assert `0`.
- `semengine@v0.1.0-alpha.15/processor/rule/definition.go:77-85`, `deadline.go:29-66`, and `natsclient/delivery_settlement.go:118-124`: native `deadline` (`1s`–`720h`) + `on_deadline` rules fire once per condition entry via `RULE_DEADLINES`; `DelayedDeliveryRetry` schedules `NakWithDelay` on semantic retry (`internal/graphio/durable.go:15,185-199`).
- `internal/rulepack/pack.go:122-124`, `config.go:28-91`, `subjects.go:25-61`: `turn-sequencing.json` forbids `Deadline`; `ProcessorConfig()` composes additional rule sets and declares `TURN_STAGES` output ports (`StageSubjectFilter = "semmachina.turn.>"`).
- `internal/boot/engine.go:833-865`, `internal/resume/reconcile.go:64,345-474,680-690`, and `internal/graphio/store.go:295,560-596`: `Reconciler` runs only at boot (`StepResume`), bounded by `const MaxAttempts = 2`, stamping `Triple.Timestamp` on `turn.resume.attempts`; `Store.GetEntityExact` returns `KVRevision` and `Store.ReconcileAt` fences writes against stale revisions via SemEngine's `projection.MutationRevisionConflict`.
- `openspec/specs/mystery-case/spec.md:58-63,93-97`, `internal/rulepack/caseflow.go:23-28`, `internal/caseflow/caseflow.go:48-54`, `internal/accusation/consumer.go:123-139`: wrong accusations stay in `accusation` with no partial disclosure and permit subsequent accusations until a correct one enters `denouement`.
- `internal/persona/failure.go:107-262`, `internal/persona/spec.go:89-97`, `internal/stage/loopfailure.go:439-481`: `LoopID`, `Iterations`, and role budget `Spec.MaxIterations` are formatted only into prose behind `turn.failure.ref`.
- `internal/vocabulary/predicates.go:26-131`, `internal/turn/recorder.go:325-348,681-738`, `internal/payload/{turnstate,turnresume}.go`, `internal/projectioncontract/contracts.go:85-96`: no `turn.time.*`, `turn.loop.*`, or `turn.resume.cap` predicates exist; `TurnBirthContract` and `phase-state` are distinct groups, so `phase-state` reconciles preserve birth predicates.

## Goals / Non-Goals

- **Goals:** Cap `MaxDeliver` at `10` on `LoopFailureWatcher` and `campaign-ledger` (including rebound durables); detect and revisit stalled turns while running via `SemEngine` `deadline`/`on_deadline` + delayed redelivery with zero global idle sweep; document and regression-test wrong-accusation retention; project turn timing, failing loop facts (including `0` iterations and detail-store failures), and resume cap onto `ENTITY_STATES`.
- **Non-Goals:** Upstream `SemEngine` changes; changing `MaxDeliver` on other consumers; exported test-only config options; world-authored cap overrides; child loop entities or successful-loop history.

## Decisions

### D1. Finite `MaxDeliver` on `LoopFailureWatcher` and `campaign-ledger`
- **Option A (Ruled / Recommended):** Set `MaxDeliver` to `10` total deliveries (`DefaultMaxDeliver = 10`) on `LoopFailureWatcher.ConsumerConfig()` (`internal/stage/loopfailure.go:291`) and `ledger.ConsumerConfig()` (`internal/ledger/stream.go:127`), including existing durables when rebound (`CreateOrUpdateConsumer`). No test-only configuration options; exercise production configs in real-NATS tests using prompt negative acknowledgements.
  - *Cost:* ~15 LOC + unit/integration test updates.
  - *Blast radius:* `internal/stage/loopfailure.go`, `internal/ledger/stream.go`, tests.
  - *Forecloses:* Unlimited retries; a prolonged transient failure can also exhaust the 10-delivery cap, and stall recovery cannot reconstruct a missing ledger entry.
- **Option B:** Keep `MaxDeliver: 0` and rely solely on `TerminateDelivery`.
  - *Cost:* 0 LOC. *Forecloses:* Broker-level cap on unclassified permanent failures (e.g., `roleOf` mismatch at `loopfailure.go:418`).
- **Adopter seam:** Existing and fresh durables automatically converge to `MaxDeliver: 10` on bind with zero caller changes.

### D2. Live stalled-turn detection and same-phase revisit
- **Option A (Ruled / Recommended):** Use a `5m` operational per-phase `deadline` + `on_deadline` rule in `internal/rulepack` (one per non-terminal phase, outside `turn-sequencing.json`) publishing `semmachina.turn.stalled.<phase>` on `TURN_STAGES` (captured by `semmachina.turn.>`). Bind a durable stall consumer in `internal/boot/engine.go` (after `StepResume` and `StepStages`) using `DelayedDeliveryRetry` (`30s` default, `MaxDeliver: 0` so revisits continue until resolved) that calls `resume.Reconciler.ReconcileTurn(ctx, turnEntityID, expectedPhase)`:
  - Read the authoritative entity and `KVRevision` via `Store.GetEntityExact` (`internal/graphio/store.go:295`). If the turn has left `expectedPhase` or is terminal (`complete`/`failed`), ack as a harmless stale-phase no-op.
  - **One attempt or artifact sighting per scheduled revisit:** Reuse the existing `turn.resume.attempts` triple's `Timestamp` (`internal/resume/reconcile.go:682`, zero new predicates). If `now - lastAttemptAt < revisitDelay`, treat the delivery as an early duplicate after an attempt/sighting write: spend no further attempt, publish no extra task, and return a delayed retry so a later due revisit can still make progress.
  - Once due, inspect `WorkQueues.Pending`: return a retryable error on read failure (never treat it as absence of work); if work is queued, leave it alone and return a delayed retry.
  - **Symmetric revision-fenced transitions & pointer repair:** Use `Recorder`'s shared `transition` path (`internal/turn/recorder.go:681-738`) to classify from `Store.GetEntityExact` (`internal/graphio/store.go:295`) and commit `phase-state` via `Store.ReconcileAt(..., rev, triples)` (`internal/graphio/store.go:560`). On `MutationRevisionConflict`, ordinary stage/failure transitions re-read and reclassify (preserving winning terminal facts); for abandonment, retain the `KVRevision` used to decide recovery (no blind retry—repeat the queue check before any fresh attempt). On redelivery after a stranded failure, run `Recorder`'s existing guarded resolved-pointer repair (`internal/turn/recorder.go:713-717`) before acknowledging, preserving terminal facts and retrying a failed repair. Keep timing overrides local to test fixtures.
  - *Cost:* ~165 LOC across `internal/rulepack`, `internal/resume`, `internal/turn`, `internal/boot`, plus real-NATS integration tests.
  - *Blast radius:* `internal/rulepack/{config,subjects}.go`, `internal/resume/reconcile.go`, `internal/turn/recorder.go`, `internal/boot/engine.go`.
  - *Forecloses:* Global periodic scans across idle worlds.
- **Option B:** Use a `type: "cron"` rule running full `Reconciler.Reconcile(ctx)` periodically.
  - *Cost:* ~100 LOC. *Forecloses:* Zero-idle-cost reactive posture (`openspec/project.md:127-132`).
- **Adopter seam:** `rulepack.ProcessorConfig()` adds the deadline rules and `semmachina.turn.stalled.*` output ports; `boot.Engine` wires the stall consumer automatically.

### D3. Wrong-accusation caseflow intent
- **Option A (Ruled / Recommended):** Keep wrong accusations in `accusation` per `openspec/specs/mystery-case/spec.md:62-63,93-97`, document the reason beside the transition tables in `internal/rulepack/caseflow.go:23-28` and `internal/caseflow/caseflow.go:48-54`, and test two successive player accusations against the same case (wrong reveals no partial answer and stays in `accusation`; subsequent correct reaches `denouement`).
  - *Cost:* ~30 LOC (comments + regression test). *Blast radius:* `internal/rulepack/caseflow.go`, `internal/caseflow/caseflow.go`, tests.
  - *Forecloses:* Returning `case.lifecycle.phase` to `investigation` after a wrong accusation.
- **Option B:** Add an `accusation -> investigation` edge and amend `mystery-case/spec.md`.
  - *Cost:* ~80 LOC + spec change. *Forecloses:* Preserving the existing spec without churn.
- **Adopter seam:** Existing `case.lifecycle.phase` readers remain unchanged.

### D4. Failing persona loop facts (`turn.loop.id`, `turn.loop.iterations`, `turn.loop.cap`)
- **Option A (Ruled / Recommended):** Declare `TurnLoopID` (`turn.loop.id`), `TurnLoopIterations` (`turn.loop.iterations`), and `TurnLoopCap` (`turn.loop.cap`, recording the role's per-spawn iteration budget `Spec.MaxIterations`) in `internal/vocabulary/predicates.go` (rule-matchable scalars). Add them to `TurnStateContract`'s `phase-state` group (`internal/projectioncontract/contracts.go:88`) and as an optional `*TurnLoopFailure` struct on `TurnState` (`internal/payload/turnstate.go`, so `Iterations == 0` is explicitly projected rather than omitted). Carry them through `persona`'s shared `record` / `failWithoutDetail` path (`internal/persona/failure.go:195-262`) via `Recorder.FailLoop` so they land atomically in the `phase-state` write even when detail storage fails.
  - *Cost:* ~75 LOC; zero extra graph round-trips.
  - *Blast radius:* `internal/vocabulary`, `internal/projectioncontract`, `internal/payload/turnstate.go`, `internal/turn/recorder.go`, `internal/persona/failure.go`.
  - *Forecloses:* Per-stage loop history on successful turns (unrequested).
- **Option B:** Separate child entity per persona loop. *Cost:* High. *Forecloses:* Direct rule matching on the turn entity.
- **Adopter seam:** Non-persona `Recorder.Fail` callers need zero changes; `persona.TurnFailer` routes through `Recorder.FailLoop`.

### D5. Turn timing (`turn.time.started`, `turn.time.ended`) and resume cap (`turn.resume.cap`)
- **Option A (Ruled / Recommended):** Declare `TurnTimeStarted` (`turn.time.started`), `TurnTimeEnded` (`turn.time.ended`), and `TurnResumeCap` (`turn.resume.cap`). Project `turn.time.started` (RFC3339Nano from `r.now().UTC()`) in `TurnBirthContract` (`acceptedEntity`) so later `phase-state` writes preserve it; project `turn.time.ended` (RFC3339Nano from `r.now().UTC()`) in `phase-state` on the first terminal transition (`complete`/`failed`) through `Recorder`'s revision-fenced shared `transition` path so concurrent stage writes and declined duplicates preserve the winning terminal facts and original end timestamp; project `turn.resume.cap` (`r.attempts`) alongside `turn.resume.attempts` in `TurnResume`.
  - *Cost:* ~65 LOC; zero extra graph writes and no retrospective timestamp fabrication.
  - *Blast radius:* `internal/vocabulary`, `internal/projectioncontract`, `internal/payload/{turnstate,turnresume}.go`, `internal/turn/recorder.go`, `internal/resume/reconcile.go`.
  - *Forecloses:* Nothing; matches `CampaignImportCompleted` RFC3339 precedent.
- **Option B:** Leave timestamps on triple metadata and keep `MaxAttempts` code-only. *Forecloses:* Rule/GraphQL access to turn start/end times and resume cap.
- **Adopter seam:** `Recorder` and `Reconciler` callers automatically populate all three facts.

## Risks / Trade-offs

- **Prolonged transient outages on D1:** Capping `LoopFailureWatcher` and `campaign-ledger` at 10 deliveries means prolonged broker/store outages can exhaust the cap; stall recovery protects waiting turns, but cannot reconstruct a missing ledger entry.
- **Existing tests:** `loopfailure_test.go:365`, `stream_test.go:115`, and `TurnState`/`TurnResume` triple-count tests must be updated alongside the new requirements.

## Migration Plan

1. Add vocabulary predicates, projection groups, and `TurnState`/`TurnResume` projections (D4, D5) with unit + `task mutate:check` tests.
2. Cap `MaxDeliver: 10` on `LoopFailureWatcher` and `campaign-ledger` (D1) with unit + real-NATS rebind/prompt-Nak tests.
3. Add per-phase `5m` deadline rules and delayed-redelivery stall consumer wired to `resume.Reconciler.ReconcileTurn` (D2) with real-NATS same-phase revisit and stale-delivery tests.
4. Document wrong-accusation retention and add two-accusation regression test (D3).
5. Run `task verify`, `task mutate:check`, and `task default`; archive after approving review record.

## Open Questions

- None. Q1 (D3 Option A) and Q2 (D1–D5 revisions, including D2 revisit dedup, symmetric `Recorder` revision fencing, and guarded resolved-pointer repair from `PR #33#issuecomment-7564857112` and `#issuecomment-7566018266`) were ruled and incorporated above.

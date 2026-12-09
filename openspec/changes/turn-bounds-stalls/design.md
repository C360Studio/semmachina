# Design: Bound Turn Redelivery, Detect Stalled Turns Live, Clarify Wrong Accusations, and Record Turn Loop & Timing Facts

## Context

Verified in this session at `6fce17b` and `semengine@v0.1.0-alpha.15` in `GOMODCACHE`:

- `semengine@v0.1.0-alpha.15/natsclient/stream.go:37-38,889-890`: `StreamConsumerConfig.MaxDeliver == 0` leaves `consumerCfg.MaxDeliver` unset (unlimited redeliveries).
- `internal/stage/loopfailure.go:284-294` and `internal/ledger/stream.go:120-130`: both set `MaxDeliver: 0`; unit tests `internal/stage/loopfailure_test.go:365` and `internal/ledger/stream_test.go:115` assert `0`.
- `semengine@v0.1.0-alpha.15/processor/rule/definition.go:77-85` and `deadline.go:29-66`: native `deadline` (`1s`–`720h`) + `on_deadline` rules are backed by `RULE_DEADLINES` (`AllowMsgSchedules: true`, `MaxMsgsPerSubject: 1`); leaving the condition cancels the timer, and `on_deadline` fires once per entry.
- `internal/rulepack/pack.go:122-124` forbids `Deadline` inside `turn-sequencing.json`; `internal/rulepack/config.go:28-91` composes `Definitions()` + `CaseLifecycleDefinitions()` and declares `TURN_STAGES` output ports (`StageSubjectFilter = "semmachina.turn.>"`, `internal/rulepack/subjects.go:31`).
- `internal/boot/engine.go:833-865` and `internal/resume/reconcile.go:64,345-392`: `Reconciler` runs only during boot (`StepResume`), bounded by `const MaxAttempts = 2`.
- `openspec/specs/mystery-case/spec.md:58-63,93-97`: explicitly requires "A wrong accusation SHALL remain in `accusation`, and a correct accusation SHALL enter terminal `denouement`." `internal/rulepack/caseflow.go:23-28`, `internal/caseflow/caseflow.go:48-54`, and `internal/accusation/consumer.go:123-139` implement this and already permit subsequent accusations while in `accusation`.
- `internal/persona/failure.go:107-222` and `internal/stage/loopfailure.go:439-481`: `LoopID`, `Iterations`, and `spec.MaxIterations` (`internal/persona/spec.go:89-97`) are formatted into prose behind `turn.failure.ref`, not projected as graph triples.
- `internal/vocabulary/predicates.go:26-131`, `internal/turn/recorder.go:325-348,681-738`, `internal/payload/turnstate.go:41-213`, `internal/payload/turnresume.go:89-155`, `internal/projectioncontract/contracts.go:85-96`: no `turn.time.*`, `turn.loop.*`, or `turn.resume.cap` predicates exist; `phase-state` already supports optional predicates (`TurnFailureRef`).

## Goals / Non-Goals

- **Goals:** Bound redeliveries on `LoopFailureWatcher` and `campaign-ledger`; detect and reconcile stalled turns while running via `SemEngine` `deadline` + `on_deadline` with zero idle traffic; clarify wrong-accusation caseflow; project turn timing, failing loop identity/count/cap, and resume cap onto `ENTITY_STATES` through `projectioncontract`.
- **Non-Goals:** Upstream `SemEngine` changes; changing `MaxDeliver` on intake/stage consumers; world-authored cap overrides; per-success-stage loop history arrays on the turn entity.

## Decisions

### D1. Finite `MaxDeliver` on `LoopFailureWatcher` and `campaign-ledger`
- **Option A (Recommended):** Set `DefaultMaxDeliver = 10` on `LoopFailureWatcher.ConsumerConfig()` (`internal/stage/loopfailure.go:291`) and `ledger.ConsumerConfig()` (`internal/ledger/stream.go:127`), with option overrides for tests, and update `loopfailure_test.go:365` and `stream_test.go:115`.
  - *Cost:* ~25 LOC + unit/integration test updates.
  - *Blast radius:* `internal/stage/loopfailure.go`, `internal/ledger/stream.go`, tests.
  - *Forecloses:* Infinite broker retries past ~5 minutes (`10 * 30s`); if a loop-failure delivery exhausts `MaxDeliver`, live stall recovery (D2) still ends/rescues the turn.
- **Option B:** Keep `MaxDeliver: 0` and rely solely on `TerminateDelivery` branches.
  - *Cost:* 0 LOC.
  - *Blast radius:* None.
  - *Forecloses:* Broker-level cap on unclassified permanent failures (e.g., `roleOf` mismatch at `loopfailure.go:418` or corrupted turn state in ledger archival).
- **Adopter seam:** Operators see a bounded redelivery ceiling (`10`) on both durables; doing nothing in callers inherits the new safe default.

### D2. Live stalled-turn detection mechanism
- **Option A (Recommended):** Add operational per-phase `deadline` + `on_deadline` rules in `internal/rulepack` (keeping `turn-sequencing.json` pure phase hops per `pack.go:122`) for each non-terminal turn phase (`accepted`, `interpreting`, `adjudicating`, `resolving`, `applying`, `companion`, `narrating`), publishing `semmachina.turn.stalled` on `TURN_STAGES` (default deadline `5m`, exceeding `NarratorTimeout * NarratorMaxIterations`, configurable for tests). Bind a durable consumer in `internal/boot/engine.go` (after `StepResume` and `StepStages`) that calls `resume.Reconciler.ReconcileTurn(ctx, turnEntityID)` to inspect live `WorkQueues.Pending` and either leave queued work alone, re-trigger within `MaxAttempts`, or fail with `FailureTurnStranded`.
  - *Cost:* ~140 LOC across `internal/rulepack`, `internal/resume`, `internal/boot`, plus real-NATS integration tests.
  - *Blast radius:* `internal/rulepack/config.go`, `internal/rulepack/subjects.go`, `internal/resume/reconcile.go`, `internal/boot/engine.go`.
  - *Forecloses:* Automatic second firing of `on_deadline` if a re-triggered turn stalls again in the *same* phase without leaving it (boot `Reconciler` still catches it; a future `cron` sweep can be added if needed).
- **Option B:** Add a `SemEngine` `type: "cron"` rule publishing a periodic sweep trigger that runs full `Reconciler.Reconcile(ctx)`.
  - *Cost:* ~100 LOC, but fires continuously even when no turns are active (violating reactive zero-idle-cost posture in `openspec/project.md:127-132`) and scans all turns every tick.
  - *Forecloses:* Zero-idle-cost operational monitoring on reactive worlds.
- **Adopter seam:** `rulepack.ProcessorConfig()` includes the deadline rules and `semmachina.turn.stalled` output port; `boot.Engine` wires the stall consumer automatically.

### D3. Wrong-accusation caseflow edge
- **Option A (Recommended):** Retain the existing `openspec/specs/mystery-case/spec.md:62-63,93-96` contract (wrong accusation stays in `accusation`; player may keep investigating or accuse again until a correct accusation enters `denouement`), document it explicitly in `internal/rulepack/caseflow.go` and `internal/caseflow/caseflow.go`, and add a regression test proving wrong-then-correct accusation progression.
  - *Cost:* ~30 LOC (comments + test); zero spec or vocabulary churn.
  - *Blast radius:* `internal/rulepack/caseflow.go`, `internal/caseflow/caseflow.go`, tests.
  - *Forecloses:* Returning the case phase label to `investigation` after a wrong accusation.
- **Option B:** Add `CaseEventAccusationIncorrect` and an `accusation -> investigation` edge in `internal/vocabulary/caseflow.go`, `internal/caseflow/caseflow.go`, `internal/rulepack/caseflow.go`, and `internal/accusation/consumer.go`, and amend `openspec/specs/mystery-case/spec.md`.
  - *Cost:* ~80 LOC + spec amendment + lifecycle/accusation test updates.
  - *Blast radius:* Vocabulary, caseflow lifecycle, rulepack, accusation consumer, mystery-case spec.
  - *Forecloses:* Distinguishing "never accused" (`investigation`) from "accused wrongly, still open" (`accusation`) in phase-only queries.
- **Adopter seam:** Callers and UI reading `case.lifecycle.phase` keep the documented 5-phase linear progression unless Option B is chosen.

### D4. Failing persona loop facts (`turn.loop.id`, `turn.loop.iterations`, `turn.loop.cap`)
- **Option A (Recommended):** Declare `TurnLoopID` (`turn.loop.id`), `TurnLoopIterations` (`turn.loop.iterations`), and `TurnLoopCap` (`turn.loop.cap`) in `internal/vocabulary/predicates.go` (rule-matchable scalars), add them to `TurnStateContract`'s `phase-state` group (`internal/projectioncontract/contracts.go:88`) as optional fields on failed `TurnState` (`internal/payload/turnstate.go`), and populate them atomically in `Recorder.Fail` / `persona.RecordCapExhausted` / `persona.RecordLoopFailed` (`internal/persona/failure.go:107-222`).
  - *Cost:* ~70 LOC; zero extra graph round-trips (lands atomically with `phase=failed` and `turn.failure.reason`).
  - *Blast radius:* `internal/vocabulary`, `internal/projectioncontract`, `internal/payload/turnstate.go`, `internal/turn/recorder.go`, `internal/persona/failure.go`.
  - *Forecloses:* Recording per-stage loop IDs for successful multi-persona turns on the single-valued `turn.loop.*` predicates (intentional: a turn runs up to 4 personas, whereas at most 1 fails the turn).
- **Option B:** Create a separate child entity per persona loop execution.
  - *Cost:* High (new entity type, birth contract, GC/lifecycle); unrequested by #3.
  - *Forecloses:* Reading failing loop facts directly from the turn entity in rules.
- **Adopter seam:** `Recorder.Fail` keeps its signature (or adds `FailWithLoop` / optional metadata) so existing non-persona callers (`applier`, `resume`, `accusation`, `caseflow`, `knowledge`) need zero changes.

### D5. Turn timing (`turn.time.started`, `turn.time.ended`) and resume cap (`turn.resume.cap`)
- **Option A (Recommended):** Declare `TurnTimeStarted` (`turn.time.started`, RFC3339Nano), `TurnTimeEnded` (`turn.time.ended`, RFC3339Nano), and `TurnResumeCap` (`turn.resume.cap`, int). Project `turn.time.started` in `TurnBirthContract` (`TurnState` on `accepted`), `turn.time.ended` in `phase-state` on terminal `complete`/`failed` transitions, and `turn.resume.cap` alongside `turn.resume.attempts` in `TurnResume` (`internal/payload/turnresume.go`, `internal/resume/reconcile.go:680-690`).
  - *Cost:* ~65 LOC; zero extra graph writes.
  - *Blast radius:* `internal/vocabulary`, `internal/projectioncontract`, `internal/payload/{turnstate,turnresume}.go`, `internal/turn/recorder.go`, `internal/resume/reconcile.go`.
  - *Forecloses:* Nothing; `turn.time.*` follows `CampaignImportCompleted` RFC3339 precedent.
- **Option B:** Leave timestamps on triple metadata (`Triple.Timestamp`) and keep `MaxAttempts` code-only.
  - *Cost:* 0 LOC.
  - *Blast radius:* None.
  - *Forecloses:* Rule conditions and GraphQL projections reading turn start/end times or comparing `turn.resume.attempts` to `turn.resume.cap`.
- **Adopter seam:** Existing `Recorder` and `Reconciler` callers automatically populate `turn.time.started`, `turn.time.ended`, and `turn.resume.cap`.

## Risks / Trade-offs

- **Deadline false positives on slow live models:** Default per-phase deadline (`5m`) exceeds `NarratorTimeout * NarratorMaxIterations` (`4m`), and the stall consumer checks `WorkQueues.Pending` before acting so a legitimately queued/in-flight persona task is left alone.
- **Existing tests asserting `MaxDeliver == 0`:** `loopfailure_test.go:365` and `stream_test.go:115` must be updated together with the new requirement.
- **Existing `TurnState` / `TurnResume` unit tests:** Tests asserting exact triple counts on `TurnState.Triples` or `TurnResume.Triples` will be updated for the new predicates.

## Migration Plan

1. Add vocabulary predicates, projection contract groups, and `TurnState`/`TurnResume` projections (D4, D5) with unit + `task mutate:check` tests.
2. Bound `MaxDeliver` on `LoopFailureWatcher` and `campaign-ledger` (D1) with unit + integration tests.
3. Add per-phase `deadline`/`on_deadline` operational rules and live stall consumer wired to `resume.Reconciler.ReconcileTurn` (D2) with real-NATS integration tests.
4. Document and regression-test wrong-accusation caseflow (D3).
5. Run `task verify`, `task mutate:check`, and `task default`; archive after approving review record.

## Open Questions

- **Q1 (Owner ruling on D3):** Confirm keeping wrong accusations in `accusation` with explicit code documentation and regression test (Option A, Recommended) vs adding a backward `accusation -> investigation` edge and amending `mystery-case/spec.md` (Option B).
- **Q2 (Owner ruling on D1–D2, D4–D5):** Approving `proposal.md` accepts Option A (Recommended) for D1 (`DefaultMaxDeliver = 10`), D2 (per-phase `deadline` + `on_deadline` at `5m` default), D4 (`turn.loop.{id,iterations,cap}` on failed turns), and D5 (`turn.time.{started,ended}` + `turn.resume.cap`).

# Bound Turn Redelivery, Detect Stalled Turns Live, Clarify Wrong Accusations, and Record Turn Loop & Timing Facts

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:06255df81f98

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Cap broker redeliveries on loop-failure and ledger consumers.** Triggered when a loop-failure or resolved-turn archival message repeatedly fails processing. Both durables—including existing durables when rebound—are capped at ten total deliveries so permanently failing messages stop spinning, while noting that prolonged outages can also exhaust the cap and stall recovery cannot reconstruct a missing ledger entry.
- **Detect and revisit stalled turns while the server stays running.** Triggered when a turn stays in a non-terminal phase past its five-minute deadline. A phase-scoped deadline check allows at most one attempt or sighting per scheduled revisit, revisits after a delay while that same phase persists, leaves queued work alone, applies recovery or abandonment only while that phase is still current, and adds zero global idle sweep.
- **Keep a wrong accusation in the accusation phase and document the intent.** Triggered when a player submits an incorrect accusation in a mystery case. The case stays in the accusation phase without revealing which part was wrong so the player can keep investigating or submit a corrected accusation until a correct one unlocks the denouement.
- **Record failing persona loop identity, iteration count, and role cap on the turn entity.** Triggered when a persona loop exhausts its budget or fails without exiting. The turn stores the loop identity, observed iteration count including zero, and the role's per-spawn iteration budget in the same failure write, even if detail storage fails.
- **Record turn start time, end time, and resume cap as graph facts.** Triggered when a turn is accepted, resumed, or reaches its first terminal phase. The turn preserves its creation timestamp across later phase writes, records its first terminal timestamp without overwriting it on duplicates, and stores the active resume cap alongside recorded resume attempts.

## Why

Issue #3 identifies five turn-observability and bounding gaps verified at `6fce17b` on `semengine@v0.1.0-alpha.15`:

1. `internal/stage/loopfailure.go:291` and `internal/ledger/stream.go:127` set `MaxDeliver: 0` (unlimited in `semengine@v0.1.0-alpha.15/natsclient/stream.go:37,889-890`), so an unhandled permanent failure redelivers forever.
2. `internal/boot/engine.go:833-865` runs `resume.Reconciler` only at boot; a turn that stalls while the process stays up is never noticed.
3. `internal/rulepack/caseflow.go:23-28` has no edge out of `accusation` on an incorrect accusation without documenting why.
4. `internal/persona/failure.go:107-222` stores persona `LoopID`, `Iterations`, and `Spec.MaxIterations` only inside prose behind `turn.failure.ref`, unreadable by rules.
5. `internal/vocabulary/predicates.go:26-131` declares no `turn.time.*` predicates, and persona/resume caps exist only as Go constants (`internal/persona/spec.go:89-97`, `internal/resume/reconcile.go:64`).

## What Changes

- Set `MaxDeliver: 10` on `LoopFailureWatcher.ConsumerConfig()` and `ledger.ConsumerConfig()` (updating existing durables on rebind via `CreateOrUpdateConsumer`) without adding test-only production options.
- Add per-phase `5m` operational `deadline` + `on_deadline` rules in `internal/rulepack` publishing `semmachina.turn.stalled.<phase>`, wired to a durable stall consumer that revisits via delayed redelivery while the same phase persists and reuses `resume.Reconciler`'s queue check, attempt budget, and `turn-stranded` disposition.
- Document the intentional `accusation`-retention rule beside the caseflow transitions (`internal/rulepack/caseflow.go`, `internal/caseflow/caseflow.go`) and test two successive player accusations against the same case.
- Declare and project `turn.loop.id`, `turn.loop.iterations` (including `0`), `turn.loop.cap` (`Spec.MaxIterations`), `turn.time.started`, `turn.time.ended`, and `turn.resume.cap` in `internal/vocabulary`, `internal/projectioncontract`, `internal/payload`, `internal/turn`, `internal/persona`, and `internal/resume`.

## Track

`design`: adds Requirements across two capabilities (`turn-sequencing`, `campaign-ledger`) and modifies boot (`internal/boot/engine.go`), JetStream consumer redelivery bounds, and turn recovery behavior.

## Non-goals

- Upstream `SemEngine` substrate changes (all required primitives—`MaxDeliver` via `CreateOrUpdateConsumer`, `deadline`/`on_deadline` on `RULE_DEADLINES`, `DelayedDeliveryRetry`, `ModeReconcile`—already ship in `semengine@v0.1.0-alpha.15`; this change is 100% game-repo work).
- Changing `MaxDeliver` on player-action intake, stage runners, or other consumers outside the two consumers named in #3.
- Allowing world packages to override engine persona iteration caps or resume budgets, or adding child entities / successful-loop history.

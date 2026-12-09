# Bound Turn Redelivery, Detect Stalled Turns Live, Clarify Wrong Accusations, and Record Turn Loop & Timing Facts

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Cap broker redeliveries on loop-failure and ledger consumers.** Triggered when a loop-failure or resolved-turn archival message repeatedly fails processing. Instead of retrying forever every thirty seconds, the broker stops redelivering after ten attempts so a permanently failing message cannot spin indefinitely, while live stall recovery still protects any waiting turn.
- **Detect and recover stalled turns while the server stays running.** Triggered when an active turn remains in a non-terminal phase past its stage deadline without advancing. The rule engine fires a deadline trigger that checks for queued work and either re-triggers the stuck stage within the existing retry budget or ends the turn explicitly, preserving zero idle traffic when no turns are active.
- **Keep a wrong accusation in the accusation phase and document the intent.** Triggered when a player submits an incorrect accusation in a mystery case. The case stays in the accusation phase so the player can keep investigating or submit another accusation until a correct one unlocks the denouement, matching the existing mystery specification rather than adding a backward transition.
- **Record failing persona loop identity, iteration count, and cap on the turn entity.** Triggered when a persona loop exhausts its budget or fails without exiting. The turn entity stores the loop identity, iterations used, and active iteration cap as structured graph facts alongside the failure reason so rules and queries can read them directly without fetching the prose detail object.
- **Record turn start time, end time, and resume cap as graph facts.** Triggered when a turn is accepted, resumed, or reaches a terminal phase. The turn entity stores its start timestamp at creation, its end timestamp at completion or failure, and its active resume attempt cap alongside recorded resume attempts so timing and bounds are queryable and rule-matchable.

## Why

Issue #3 identifies five turn-observability and bounding gaps verified at `6fce17b` on `semengine@v0.1.0-alpha.15`:

1. `internal/stage/loopfailure.go:291` and `internal/ledger/stream.go:127` set `MaxDeliver: 0` (unlimited in `semengine@v0.1.0-alpha.15/natsclient/stream.go:37,889-890`), so an unhandled permanent failure redelivers forever.
2. `internal/boot/engine.go:833-865` runs `resume.Reconciler` only at boot; a turn that stalls while the process stays up is never noticed.
3. `internal/rulepack/caseflow.go:23-28` has no edge out of `accusation` on an incorrect accusation without documenting why.
4. `internal/persona/failure.go:107-222` stores persona `LoopID` and `Iterations` only inside prose behind `turn.failure.ref`, unreadable by rules.
5. `internal/vocabulary/predicates.go:26-131` declares no `turn.time.*` predicates, and persona/resume caps exist only as Go constants (`internal/persona/spec.go:89-97`, `internal/resume/reconcile.go:64`).

## What Changes

- Set positive `DefaultMaxDeliver` (`10`) on `LoopFailureWatcher.ConsumerConfig()` and `ledger.ConsumerConfig()`, updating tests and specs.
- Add per-phase `SemEngine` `deadline` + `on_deadline` operational rules in `internal/rulepack` publishing `semmachina.turn.stalled`, wired to a durable live stall consumer backed by `resume.Reconciler` single-turn reconciliation.
- Document the intentional `accusation`-retention rule in `internal/rulepack/caseflow.go` and `internal/caseflow/caseflow.go` with a regression test (unless the owner chooses Option B in `design.md` D3).
- Declare and project `turn.loop.id`, `turn.loop.iterations`, `turn.loop.cap`, `turn.time.started`, `turn.time.ended`, and `turn.resume.cap` in `internal/vocabulary`, `internal/projectioncontract`, `internal/payload`, `internal/turn`, `internal/persona`, and `internal/resume`.

## Track

`design`: adds Requirements across two capabilities (`turn-sequencing`, `campaign-ledger`) and modifies boot (`internal/boot/engine.go`), JetStream consumer redelivery bounds, and turn recovery behavior.

## Non-goals

- Upstream `SemEngine` substrate changes (all required primitives—`MaxDeliver`, `deadline`/`on_deadline` on `RULE_DEADLINES`, `ModeReconcile`—already ship in `semengine@v0.1.0-alpha.15`; this change is 100% game-repo work).
- Changing `MaxDeliver` on player-action intake, stage runners, or other consumers outside the two consumers named in #3.
- Allowing world packages to override engine persona iteration caps or resume budgets.

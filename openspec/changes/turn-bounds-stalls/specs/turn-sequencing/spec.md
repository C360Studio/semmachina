## ADDED Requirements

### Requirement: Loop-failure consumer bounds broker redeliveries
The durable loop-failure consumer (`LoopFailureWatcher`) SHALL configure a positive `MaxDeliver`
ceiling (default `10`) rather than unlimited redeliveries (`0`), so an unhandled permanent failure
does not redeliver indefinitely on `AGENT`.

#### Scenario: Failing loop-failure delivery stops at MaxDeliver
- **WHEN** a loop-failure delivery repeatedly returns a retryable error without being acknowledged
- **THEN** JetStream stops redelivering after `MaxDeliver` attempts rather than looping forever

### Requirement: Stalled turns are detected and reconciled while running
Each non-terminal turn phase SHALL have an operational `SemEngine` wall-clock `deadline` +
`on_deadline` rule that publishes `semmachina.turn.stalled` on `TURN_STAGES` when a turn remains in
that phase past its configured deadline without leaving it. A durable stall consumer SHALL inspect
live queued work for that turn and either leave queued work alone, re-trigger the parked stage
within the turn's bounded resume budget, or end the turn with `turn-stranded`.

#### Scenario: Turn stalled while process stays up is recovered without restart
- **WHEN** a turn remains parked in a non-terminal phase past its stage deadline with no queued
  stage trigger or persona task while the engine remains running
- **THEN** the `on_deadline` rule publishes `semmachina.turn.stalled`, the stall consumer records
  the next resume attempt and re-triggers the parked stage (or fails the turn with `turn-stranded`
  once its resume budget is exhausted)

#### Scenario: Turn with active queued work is not double-triggered by deadline
- **WHEN** `semmachina.turn.stalled` fires for a turn that still has an unacknowledged stage
  trigger or persona task queued
- **THEN** the stall consumer leaves the turn alone without publishing a duplicate trigger

### Requirement: Turn timing, failing persona loop, and cap facts are graph predicates
The turn entity SHALL record `turn.time.started` (RFC3339Nano) at atomic creation and
`turn.time.ended` (RFC3339Nano) on terminal transition (`complete` or `failed`). When a persona
loop failure ends a turn, the turn entity SHALL record `turn.loop.id`, `turn.loop.iterations`, and
`turn.loop.cap` as rule-matchable scalars alongside `turn.failure.reason`. When stranded-turn
recovery records `turn.resume.attempts`, it SHALL also record `turn.resume.cap` with the active
attempt budget.

#### Scenario: Turn birth and terminal transition stamp start and end times
- **WHEN** a turn is accepted and later transitions to `complete` or `failed`
- **THEN** `turn.time.started` is present from creation and `turn.time.ended` is present once
  terminal, both as RFC3339Nano strings on the turn entity

#### Scenario: Persona loop failure projects loop identity, iterations, and cap
- **WHEN** a persona loop exhausts its iteration budget or fails without exiting
- **THEN** `turn.loop.id`, `turn.loop.iterations`, and `turn.loop.cap` land on the turn entity as
  rule-matchable predicates alongside `turn.failure.reason`

#### Scenario: Resume attempt recording stamps the active resume cap
- **WHEN** stranded-turn recovery persists `turn.resume.attempts` on a turn
- **THEN** `turn.resume.cap` is persisted alongside it with the reconciler's configured attempt cap

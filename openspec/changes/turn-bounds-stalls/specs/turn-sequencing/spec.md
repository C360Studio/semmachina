## ADDED Requirements

### Requirement: Loop-failure consumer bounds broker redeliveries
The durable loop-failure consumer (`LoopFailureWatcher`) SHALL configure `MaxDeliver` to `10` total
deliveries rather than unlimited redeliveries (`0`), including updating an existing durable when
rebound, so an unhandled permanent failure does not redeliver indefinitely on `AGENT`.

#### Scenario: Failing loop-failure delivery stops at ten total deliveries
- **WHEN** a loop-failure delivery (on a fresh or rebound pre-existing durable) repeatedly receives
  a negative acknowledgement without being acknowledged
- **THEN** JetStream stops redelivering after 10 total deliveries rather than looping forever

### Requirement: Stalled turns are detected and revisited while running
Each non-terminal turn phase SHALL have a `5m` operational `deadline` + `on_deadline` rule
publishing `semmachina.turn.stalled.<phase>` on `TURN_STAGES`. A durable stall consumer SHALL check
live queued work, reuse the reconciler's attempt budget and stranded-turn disposition, revisit via
delayed redelivery while that same phase persists, and acknowledge once the turn leaves that phase
or becomes terminal.

#### Scenario: Turn stalled while process stays up is revisited and recovered or abandoned
- **WHEN** a turn remains parked in a non-terminal phase past its stage deadline while the server
  stays continuously up (whether waiting on queued work, counting a finished-stage artifact, or
  re-stalling after a re-trigger)
- **THEN** the `on_deadline` rule triggers the phase-scoped stall check, delayed redelivery
  revisits the turn while that same phase persists, and the turn is re-triggered within its attempt
  budget or ended with `turn-stranded` once exhausted

#### Scenario: Queued work and duplicate stall checks spend no extra attempts
- **WHEN** a stall check (or duplicate delivery of a check) observes queued stage or persona work
  for the turn
- **THEN** the stall consumer leaves the turn alone without spending an attempt or spawning an
  extra task, and schedules a delayed revisit while that phase persists

#### Scenario: Stale phase notification and queue read failure are handled safely
- **WHEN** a stall check arrives for a phase the turn already left (including after turn
  completion) or when reading live queues fails
- **THEN** a stale phase notification is acknowledged as a harmless no-op, whereas a failed queue
  read is retried and never treated as absence of work

### Requirement: Turn timing, failing persona loop, and cap facts are graph predicates
The turn entity SHALL project `turn.time.started` (RFC3339Nano) at birth and `turn.time.ended` on
its first terminal transition (`complete` or `failed`), preserving both timestamps. Persona loop
failures SHALL project `turn.loop.id`, `turn.loop.iterations` (including `0`), and `turn.loop.cap`
(`Spec.MaxIterations`) in `phase-state`, even if detail storage fails. Resume attempts SHALL also
project `turn.resume.cap`.

#### Scenario: Turn birth and first terminal transition preserve start and end timestamps
- **WHEN** a turn is accepted, advances through phases, reaches `complete` or `failed`, and later
  receives a duplicate terminal transition
- **THEN** `turn.time.started` persists unchanged from birth and `turn.time.ended` persists
  unchanged from the first terminal transition, both as RFC3339Nano strings

#### Scenario: Persona loop failure projects loop facts including zero iterations and detail loss
- **WHEN** a persona loop ends without exiting (including with `0` observed iterations or when
  detail storage refuses the write)
- **THEN** `turn.loop.id`, `turn.loop.iterations`, and `turn.loop.cap` land on the turn entity as
  rule-matchable predicates in the same `phase-state` write alongside `turn.failure.reason`

#### Scenario: Resume attempt recording stamps the active resume cap
- **WHEN** stranded-turn recovery persists `turn.resume.attempts` on a turn
- **THEN** `turn.resume.cap` is persisted in the same write with the reconciler's configured cap

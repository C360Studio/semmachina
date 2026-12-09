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
publishing `semmachina.turn.stalled.<phase>` on `TURN_STAGES`. A durable stall consumer SHALL allow
at most one recovery attempt or artifact sighting per scheduled revisit for the same turn and phase,
apply recovery or abandonment only while that expected phase is current (including at the terminal
write), revisit via delayed redelivery while that phase persists, and acknowledge once left or
terminal.

#### Scenario: Turn stalled while process stays up is revisited and recovered or abandoned
- **WHEN** a turn remains parked in a non-terminal phase past its stage deadline while the server
  stays continuously up (whether waiting on queued work, counting a finished-stage artifact, or
  re-stalling after a re-trigger)
- **THEN** the `on_deadline` rule triggers the phase-scoped stall check, delayed redelivery
  revisits the turn while that same phase persists, and the turn is re-triggered within its attempt
  budget or ended with `turn-stranded` once exhausted

#### Scenario: Duplicate after attempt write or queued work spends no extra attempt
- **WHEN** a duplicate stall check arrives after an artifact-only attempt write (before the next
  revisit is due) or while stage or persona work is queued
- **THEN** the stall consumer spends no further attempt and spawns no extra task, while a later due
  revisit can still make progress

#### Scenario: Both stage-vs-abandonment commit orders and resolved-pointer repair are safe
- **WHEN** a stage transition and stranded abandonment race in either commit order, a stranded
  abandonment commits its terminal phase before failing to write the player's resolved-turn
  pointer, a stale phase notification arrives, or reading live queues fails
- **THEN** `Recorder`'s shared revision-fenced transition preserves the winning terminal facts in
  both commit orders, redelivery after a stranded failure runs the guarded resolved-pointer repair
  before acknowledging (retrying if repair fails), stale notifications acknowledge harmlessly, and
  failed queue reads retry without treating work as absent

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

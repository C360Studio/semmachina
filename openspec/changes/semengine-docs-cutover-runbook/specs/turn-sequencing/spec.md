## MODIFIED Requirements

### Requirement: Idempotency under duplicate delivery
Duplicate delivery of any message in the turn pipeline SHALL NOT create a second turn,
re-run a completed stage, re-apply effects, or duplicate a ledger entry. Stage triggers
SHALL be guarded by the turn phase such that a duplicate trigger observing an
already-advanced phase is a no-op.

#### Scenario: Duplicate action delivery
- **WHEN** the same `PlayerAction` message is delivered twice
- **THEN** exactly one turn entity exists for its `action_id` and the second delivery is
  acknowledged without side effects

#### Scenario: Duplicate stage trigger past the stage
- **WHEN** a stage trigger fires for a turn whose phase has already moved past that stage
- **THEN** the trigger is a no-op: no write occurs and no artifact changes

#### Scenario: Duplicate stage trigger inside the stage
- **WHEN** a stage trigger fires for a turn still in that stage's own phase, because the
  previous attempt was interrupted
- **THEN** the stage resumes and the turn ends carrying exactly one of each artifact, with
  effects applied exactly once — this comes from idempotency (seeded dice, `turn_id`-derived
  batch identity, replace-writes), not from suppressing the second execution. A
  deterministic stage re-executes byte-identically; a **persona** stage re-executes and its
  interrupted attempt is replaced by a single completed one, at the cost of one re-billed
  call. Replace-writes converge on *one* value, not on the *same* value, so a resumed
  persona stage does not promise the output the interrupted attempt would have produced

#### Scenario: Persona task was stored but its PubAck was lost
- **WHEN** the agent stream stores a persona task but the stage caller observes an error,
  and redelivery in the same persisted resume generation publishes the same deterministic
  `TaskID` again within the configured agent-stream retention horizon
- **THEN** both publishes carry that `TaskID` as `Nats-Msg-Id`, JetStream stores and
  delivers one task, and the redelivery does not buy a second model call. This is a bounded
  local crash-window guarantee, not universal at-most-once billing: `MaxBytes` plus
  `DiscardOld` followed by a NATS restart, or an operator purge, can remove both the old
  task and the server's recoverable duplicate evidence; durable TaskID claims/fencing remain
  tracked for `SemEngine` persona-layer durable dispatch fencing (formerly SemStreams `#807`)

#### Scenario: Recovery replaces acknowledged persona work that produced no artifact
- **WHEN** a persona task was acknowledged without producing its stage artifact and the boot
  pass persists resume attempt N before re-triggering that stage
- **THEN** both persona roles derive their task ID from the assembled turn: generation zero
  retains the legacy `role-turn` ID, generation N uses `role/turn/resume/N` with a delimiter
  forbidden in validated turn IDs, and retries within generation N still deduplicate while
  the intentional recovered execution is accepted as new work without colliding with another
  valid turn's generation-zero ID

#### Scenario: A skipped stage is an error, not a decline
- **WHEN** a trigger would advance a turn past a stage that never ran
- **THEN** the transition is refused as illegal rather than silently declined, because a
  stale trigger and a wiring bug are otherwise indistinguishable — while the turn is still
  running; a terminal turn declines every trigger, including a skipping one

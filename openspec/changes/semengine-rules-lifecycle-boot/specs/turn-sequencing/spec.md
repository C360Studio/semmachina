## MODIFIED Requirements

### Requirement: Rule-chain sequencing with conditional roll
Rules matching structured triples (never prose, reference-only payloads) SHALL drive turns:
accepted action triggers interpretation (or no-op) then adjudication; roll verdicts trigger dice
(`turn.roll.band` `in` matched to `MechanicSpec.RollBands()`) then effects; committed effects and
knowledge grants trigger companion work (or no-op); committed companion resolution triggers
narration. Rejected batches fail with a failure code and no narration; fictional denials narrate
via `auto`.

#### Scenario: Roll-requiring verdict routes through dice
- **WHEN** a verdict lands with a class that requires a roll
- **THEN** the dice component is triggered, and effect application is triggered only
  after the roll result lands

#### Scenario: No-roll verdict skips dice
- **WHEN** a verdict lands with a class that does not require a roll
- **THEN** effect application is triggered directly with the verdict's `auto` band and no
  roll-result triple is ever created for the turn

#### Scenario: Drifted roll-band list fails rule-pack load
- **WHEN** `turn-sequencing.json`'s `turn.roll.band` `in` values disagree with
  `MechanicSpec.RollBands()`
- **THEN** rule-pack loading fails before boot rather than stalling turns in `resolving`

#### Scenario: Rejected effect batch fails without narration while fictional denial narrates
- **WHEN** effect application rejects a proposed intent batch as a closed-vocabulary fault
- **THEN** the turn moves to terminal `failed` and delivers the resolution summary with its
  player-visible failure code rather than prose, whereas a fictional denial with failure-shaped
  `auto` intents narrates normally

#### Scenario: Non-mystery interpretation is a deterministic no-op
- **WHEN** a turn does not belong to an active mystery case
- **THEN** the interpreting stage commits one no-op artifact without a casekeeper model
  call and advances normally

#### Scenario: Turn without a companion is a deterministic no-op
- **WHEN** the player has no active companion bond or no structured companion trigger
- **THEN** the companion stage commits one silent no-op artifact without a companion model
  call and advances to narration

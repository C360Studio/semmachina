## MODIFIED Requirements

### Requirement: Rule-chain sequencing with conditional roll
Turn progression SHALL be driven by rules matching structured triples, never prose, with reference-only
payloads: accepted → interpreting → adjudicating → optional dice resolving → applying → companion →
narrating → complete (or `failed` on rejected effect batches without narration). The pack's
`turn.roll.band` `in` values SHALL be cross-validated at load against `MechanicSpec.RollBands()` so
rule routing stays synchronized with the active mechanic contract.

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

#### Scenario: Non-mystery interpretation is a deterministic no-op
- **WHEN** a turn does not belong to an active mystery case
- **THEN** the interpreting stage commits one no-op artifact without a casekeeper model
  call and advances normally

#### Scenario: Turn without a companion is a deterministic no-op
- **WHEN** the player has no active companion bond or no structured companion trigger
- **THEN** the companion stage commits one silent no-op artifact without a companion model
  call and advances to narration

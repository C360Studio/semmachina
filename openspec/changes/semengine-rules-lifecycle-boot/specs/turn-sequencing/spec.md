## ADDED Requirements

### Requirement: Turn roll-band rules match the active mechanic contract
The turn-sequencing rule pack's `turn.roll.band` `in` condition values SHALL be cross-validated at
load time against `MechanicSpec.RollBands()` for the active mechanic contract so rule routing cannot
drift from the dice mechanic's declared roll bands.

#### Scenario: Drifted roll-band list fails rule-pack load
- **WHEN** `turn-sequencing.json`'s `turn.roll.band` `in` values disagree with
  `MechanicSpec.RollBands()`
- **THEN** rule-pack loading fails before boot rather than stalling turns in `resolving`

### Requirement: Effect-rejection failure remains distinct from fictional denial
A closed-vocabulary effect rejection SHALL terminate the turn with a player-visible failure code
and no narration, while a fictional denial carrying failure-shaped `auto` intents SHALL narrate
normally.

#### Scenario: Rejected effect batch fails without narration while fictional denial narrates
- **WHEN** effect application rejects a proposed intent batch as a closed-vocabulary fault
- **THEN** the turn moves to terminal `failed` and delivers the resolution summary with its
  player-visible failure code rather than prose, whereas a fictional denial with failure-shaped
  `auto` intents narrates normally

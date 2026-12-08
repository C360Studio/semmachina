## ADDED Requirements

### Requirement: Turn roll-band rules match the active mechanic contract
The turn-sequencing rule pack's `turn.roll.band` `in` condition values SHALL be cross-validated at
load time against `MechanicSpec.RollBands()` for the active mechanic contract so rule routing cannot
drift from the dice mechanic's declared roll bands.

#### Scenario: Drifted roll-band list fails rule-pack load
- **WHEN** `turn-sequencing.json`'s `turn.roll.band` `in` values disagree with
  `MechanicSpec.RollBands()`
- **THEN** rule-pack loading fails before boot rather than stalling turns in `resolving`

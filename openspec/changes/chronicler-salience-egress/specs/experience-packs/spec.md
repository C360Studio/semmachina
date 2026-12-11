## ADDED Requirements

### Requirement: Mechanics packs declare optional salience thresholds and turn-bound salience rules
Each `mechanics_packs.<name>` entry in `packs.yaml` MAY declare `salience_threshold` (`disabled`,
`low`, `moderate`, `high`; default `disabled`) and stateless `SemEngine` `expression`
`salience_rules` over immutable source-turn facts. Invalid thresholds, live/mutable or undeclared
rule fields, stateful operators, or salience keys on `persona_packs` SHALL refuse loading before
broker touch, and any active threshold SHALL require `chronicler` coverage in `persona_pack`.

#### Scenario: Omitted salience configuration defaults to disabled without requiring chronicler
- **WHEN** a package omits `salience_threshold` and `salience_rules` on its selected mechanics pack
  (or has no `packs.yaml`) and ships only `adjudicator` and `narrator` personas
- **THEN** experience resolution succeeds with effective threshold `disabled`, zero structural
  salience rules, and no chronicler tasks queued during play

#### Scenario: Live mutable case phase or missing chronicler role refuses before boot
- **WHEN** a mechanics pack declares `salience_threshold: moderate` with a persona pack lacking
  `chronicler`, or declares a `salience_rules` condition referencing live mutable `case.phase` (instead
  of immutable turn-bound `case.solved`, `case.accusation_outcome`, or `case.event_kind`), an
  undeclared/secret field, or stateful `transition`
- **THEN** `LoadPackage` / experience resolution refuses before campaign claim or broker touch,
  naming `packs.yaml` and the offending pack, role, or rule field

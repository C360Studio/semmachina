## ADDED Requirements

### Requirement: Mechanics packs declare optional chronicler salience thresholds
Each `mechanics_packs.<name>` entry in `packs.yaml` MAY declare `salience_threshold` from the
closed set `disabled`, `low`, `moderate`, `high`, defaulting omitted values (and packages without
`packs.yaml`) to `disabled`. Unknown threshold values or `salience_threshold` on `persona_packs`
SHALL fail package loading before broker touch, and any selected non-`disabled` threshold SHALL
require the paired `persona_pack` to cover the `chronicler` role.

#### Scenario: Omitted salience threshold defaults to disabled without requiring chronicler coverage
- **WHEN** a package omits `salience_threshold` on its selected mechanics pack (or has no
  `packs.yaml`) and ships only `adjudicator` and `narrator` personas
- **THEN** experience resolution succeeds with effective threshold `disabled` and no chronicler
  tasks are queued during play

#### Scenario: Enabled salience threshold requires chronicler persona coverage before boot
- **WHEN** a selected mechanics pack declares `salience_threshold: moderate` and the paired persona
  pack lacks a persona serving `chronicler`
- **THEN** experience resolution fails closed before campaign claim or broker touch, naming the
  persona pack and missing `chronicler` role

## ADDED Requirements

### Requirement: Read surface derives readiness and optional case diagnostics from the loaded world package
`cmd/bellweather-surface-stack` SHALL default `-world` and `-config` to Bellweather, derive GraphQL
readiness from the loaded world package's active scene location (`scene.location.current`), emit
non-secret `player_id` and `world_template` in its ready manifest, and treat `mystery.case`
diagnostics as optional when `pkg.Mystery == nil` so non-mystery RPG worlds boot cleanly through
`/play` without launcher rework.

#### Scenario: Bellweather mystery package derives its active scene location and enforces case diagnostics
- **WHEN** `cmd/bellweather-surface-stack` loads `fixtures/worlds/bellweather-maze` with its default
  configuration
- **THEN** GraphQL readiness resolves `fete-green-place` from the active `fete-green` scene's
  `scene.location.current` triple (not a hardcoded constant), the ready manifest emits the derived
  `player_id` and `world_template: "bellweather-maze"`, and `GET /ready` and `GET /turns/{turnID}`
  enforce the `mystery.case` lifecycle phase invariant

#### Scenario: Non-mystery world package boots through the read surface without mystery.case diagnostics
- **WHEN** `cmd/bellweather-surface-stack` loads a non-mystery world package such as
  `fixtures/worlds/starter` (`pkg.Mystery == nil`)
- **THEN** GraphQL readiness derives the active scene's resolved location (`gatehouse-place`), the
  ready manifest emits the package's `world_template` (`"starter"`) and resolved `player_id`,
  `GET /ready` verifies authoritative `ENTITY_STATES` readback on that location and returns HTTP
  `200` `{"ready":true}`, and `GET /turns/{turnID}` returns `"case_phase":null` without failing on a
  missing `mystery.case` entity

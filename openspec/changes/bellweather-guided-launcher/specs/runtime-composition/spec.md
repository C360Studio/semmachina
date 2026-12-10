## ADDED Requirements

### Requirement: Read surface derives readiness, required keys, and optional case diagnostics from the loaded world package
`cmd/bellweather-surface-stack` SHALL default `-world` and `-config` to Bellweather, validate the
selected config's required `api_key_env` keys at paid startup, complete the existing GraphQL probe
against the active scene's resolved location before advertising readiness (emitting non-secret
`player_id`, `world_template`, and `readiness_location_id`), and check `mystery.case` diagnostics
when present while skipping that check otherwise (`"case_phase": null`).

#### Scenario: Bellweather mystery package derives its active scene location and enforces case diagnostics
- **WHEN** `cmd/bellweather-surface-stack` loads `fixtures/worlds/bellweather-maze` with its default
  configuration
- **THEN** GraphQL readiness resolves `fete-green-place` from the active `fete-green` scene's
  `scene.location.current` triple (not a hardcoded constant), the ready manifest emits the derived
  `player_id`, `world_template: "bellweather-maze"`, and `readiness_location_id`, and `GET /ready`
  and `GET /turns/{turnID}` enforce the `mystery.case` lifecycle phase invariant

#### Scenario: Non-mystery world package boots through the read surface without mystery.case diagnostics
- **WHEN** `cmd/bellweather-surface-stack` loads a non-mystery world package such as
  `fixtures/worlds/starter` (`pkg.Mystery == nil`), including with a config declaring a non-Gemini
  `api_key_env` while `GEMINI_API_KEY` is absent
- **THEN** paid startup validates only the selected config's required `api_key_env` keys, the
  existing GraphQL probe completes against `gatehouse-place` before readiness is advertised, the
  ready manifest emits `world_template: "starter"`, `player_id`, and `readiness_location_id`,
  `GET /ready` skips the mystery case check and returns HTTP `200` `{"ready":true}`, and
  `GET /turns/{turnID}` returns `"case_phase":null` accepted by the surface turn diagnostic consumer

## ADDED Requirements

### Requirement: Injected verdict contract and cache-stable tool schema
The adjudicator's terminal-tool schema builder and verdict executor SHALL accept an injected
`VerdictContract` built at the composition root (backed by `2d6-pbta/v1` in Milestone 1) with zero
package-global `vocabulary.Sets()` reads in `internal/persona`. All enums and property lists in the
contract SHALL be canonically sorted so serialized `ToolDefinition` JSON is byte-identical across
builds. Invalid arguments SHALL return `ToolErrorInvalidArgs` for in-loop model self-correction.

#### Scenario: Schema and executor share one injected contract
- **WHEN** the composition root builds a `VerdictContract` and injects it into both the adjudicator
  tool schema and the verdict executor
- **THEN** both accept and reject the exact same closed scalar, modifier, band, and effect sets
  without consulting package-global `vocabulary.Sets()`

#### Scenario: ToolDefinition JSON is byte-identical across 100 iterations
- **WHEN** the adjudicator's `ToolDefinition` is constructed and JSON-marshaled 100 times
- **THEN** all 100 serialized byte sequences are identical

#### Scenario: Invalid arguments trigger in-loop self-correction
- **WHEN** the adjudicator calls `submit_verdict` with an out-of-vocabulary class or mismatched
  band set
- **THEN** the executor returns `ToolErrorInvalidArgs` with a nil Go error and the runner feeds the
  refusal back to the model for correction up to the task's iteration cap

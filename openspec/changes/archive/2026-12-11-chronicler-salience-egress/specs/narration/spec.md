## MODIFIED Requirements

### Requirement: Closed exit contract
The narrator's terminal tool SHALL emit only: the prose ObjectStore reference, a closed
`salience` level from the registered salience vocabulary (`none`, `low`, `moderate`, `high`;
defaulting omitted `salience` to `none` and rejecting any non-member value), and rule-opaque
metadata. Any rule-matched field in the narrator's exit SHALL take values only from the registered
vocabulary, and narration completion SHALL still write only `turn.narration.ref` onto the turn
entity.

#### Scenario: Narration completes the turn with closed salience
- **WHEN** the narrator's terminal tool exits successfully with a valid `salience` value (or with
  `salience` omitted, normalized to `none`)
- **THEN** the stored narration artifact records the normalized `salience` level, the turn entity
  carries only the prose reference in its narration group, and the turn enters phase `complete`

#### Scenario: Narration rejects out-of-vocabulary salience
- **WHEN** the narrator's terminal tool is called with a `salience` value outside the closed
  salience vocabulary
- **THEN** tool execution refuses the call as invalid arguments without writing to `ObjectStore` or
  committing `turn.narration.ref`

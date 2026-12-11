# narration Specification

## Purpose
TBD - created by archiving change turn-loop-vertical-slice. Update Purpose after archive.
## Requirements
### Requirement: Narrator voices committed outcomes only
The narrator persona SHALL run only after effect application, case knowledge grants, and
companion resolution have committed. It SHALL read the verdict, roll result, applied or
rejected effects, committed case and companion decisions, and current scene facts from the
centralized player-narration projection assembled at execution time. The narrator SHALL
narrate only the outcome and revelations that actually committed, SHALL have no tool
capable of world mutation, and SHALL NOT decide what a companion knows, whether the
companion intervenes, or which hint level applies.

Canonical solution facts SHALL remain absent from narrator context until a correct
accusation enters `denouement`; the denouement narrator may then receive the solution
through its dedicated purpose.

#### Scenario: Narration reflects the committed band
- **WHEN** a turn's roll selected the `partial` band and its effects committed
- **THEN** the narration voices a partial success consistent with the applied effects,
  and no world state differs before and after the narration stage

#### Scenario: Narrator cannot mutate
- **WHEN** the narrator persona executes
- **THEN** its available tools contain no mutation-capable tool, and the turn's applied
  effects are identical before and after narration

#### Scenario: Narrator voices a committed companion decision
- **WHEN** the companion commits a `quip`, `recall`, or `hint` decision
- **THEN** narration may give it the companion's configured voice without adding evidence
  absent from the committed decision and player-authorized projection

#### Scenario: Solution is withheld until denouement
- **WHEN** the case has not entered `denouement`
- **THEN** canonical solution canaries are absent from narrator prompt and model bytes

### Requirement: Prose to ObjectStore with reference triple
Narration prose SHALL be written to ObjectStore first; a reference triple on the turn
entity SHALL be committed only after the prose write succeeds. Prose SHALL never be
inlined into triples, rule payloads, or KV values.

#### Scenario: Write ordering
- **WHEN** the process crashes between the prose write and the reference commit
- **THEN** after restart the turn resumes narration, and a reference triple never points
  at a missing object (an unreferenced orphan object is acceptable)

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

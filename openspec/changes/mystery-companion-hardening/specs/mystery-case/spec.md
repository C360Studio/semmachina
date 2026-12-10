## MODIFIED Requirements

### Requirement: Authored mystery case is complete and protected
Each mystery package SHALL declare one case with a canonical culprit, method, motive, ordered
timeline, suspects, and evidence (six suspects and twelve clues or red herrings in Bellweather).
Package validation, import, rules, effects, and every `SemMachina` projection contract SHALL
classify canonical solution and truth-status predicates as immutable and rule-opaque and reject
post-import mutation.

#### Scenario: Bellweather package is structurally complete
- **WHEN** the Bellweather package is validated
- **THEN** it contains one case, six suspects, twelve evidence entities including multiple
  red herrings, and complete culprit, method, motive, and ordered timeline references

#### Scenario: Package-local truth mutation is rejected
- **WHEN** package validation, import, a world rule, or an effect intent encounters a protected
  canonical solution or truth-status mutation
- **THEN** the domain gate rejects it before the authored value can change

#### Scenario: Projection writers cannot rewrite canonical truth
- **WHEN** any `SemMachina` projection contract write attempts to mutate any resident protected
  predicate (`case.solution.culprit`, `case.solution.method`, `case.solution.motive`,
  `evidence.truth-status.current`) after import against real `SemEngine` `graph-ingest`
- **THEN** the write is rejected before mutation and the resident authored value remains unchanged;
  raw non-contract `graph-ingest` rejection remains tracked as an upstream `SemEngine` ask

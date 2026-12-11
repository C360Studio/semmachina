## MODIFIED Requirements

### Requirement: Authored mystery case is complete and protected
Each mystery package SHALL declare one case with a canonical culprit, method, motive, ordered
timeline, suspects, and evidence (six suspects and twelve clues or red herrings in Bellweather).
Package validation, import, rules, effects, and every registered `SemMachina` birth predicate
list and reconcile group SHALL classify canonical solution and truth-status predicates as
immutable and rule-opaque and reject post-import mutation.

#### Scenario: Bellweather package is structurally complete
- **WHEN** the Bellweather package is validated
- **THEN** it contains one case, six suspects, twelve evidence entities including multiple
  red herrings, and complete culprit, method, motive, and ordered timeline references

#### Scenario: Package-local truth mutation is rejected
- **WHEN** package validation, import, a world rule, or an effect intent encounters a protected
  canonical solution or truth-status mutation
- **THEN** the domain gate rejects it before the authored value can change

#### Scenario: Projection writers cannot rewrite canonical truth
- **WHEN** every registered birth predicate list and reconcile group is checked against
  `case.solution.culprit`, `case.solution.method`, `case.solution.motive`, and
  `evidence.truth-status.current`, and applicable game contracts attempt all four against real
  `SemEngine` `graph-ingest` with valid entity, type, and revision
- **THEN** each protected write is refused before mutation and the original resident value reads
  back unchanged; post-import mutation and operator writes at the authoritative substrate write
  boundary remain tracked in one linked upstream `SemEngine` issue

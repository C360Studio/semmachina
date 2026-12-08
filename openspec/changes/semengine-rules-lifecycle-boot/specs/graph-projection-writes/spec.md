## ADDED Requirements

### Requirement: Native reads reject malformed source-less records
Native exact (`GetEntityExact`) and batch (`GetEntities`) graph reads SHALL enforce `SemEngine`
statement-metadata validation strictly with zero legacy `semstreams` lifecycle source backfill,
failing closed on malformed source-less triples such as `lifecycle.unrelated.value` and
`world.transition.label`.

#### Scenario: Native exact and batch reads fail closed on source-less triples
- **WHEN** `GetEntityExact` or `GetEntities` decodes an entity carrying a source-less triple such as
  `lifecycle.unrelated.value` or `world.transition.label`
- **THEN** both read paths fail closed with a statement-metadata validation error and perform no
  legacy source backfill

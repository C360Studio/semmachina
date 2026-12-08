## MODIFIED Requirements

### Requirement: Deterministic template-to-instance ID mapping
The importer SHALL map each `local_id` to the ADR-102 six-part entity ID
`{org}.{platform}.{world_ns}.{domain}.{type}.{local_id}` (`org` and `platform` from instance
config, `{domain}.{type}` from `EntityTypeSpec.DomainType`), record template provenance on the
`campaign` entity (`campaign.template.id`), rewrite `local:` references, and validate every
produced ID against six-part and length limits before materialization.

#### Scenario: Mapping is deterministic
- **WHEN** the same package is imported twice into the same org, deployment platform, and world
  namespace
- **THEN** every entity receives the same six-part ADR-102 ID both times and the `campaign` entity
  carries the template ID as a birth fact

#### Scenario: Dangling local reference fails the import
- **WHEN** an entity's triples reference a `local:` ID that no entity in the package
  declares
- **THEN** the import fails before materialization, naming the dangling reference

## MODIFIED Requirements

### Requirement: Activation barriers use registered upstream component managers
The composition root SHALL validate every component manifest offline with `SemEngine`
`composition.Validate` and cross-barrier checks before starting one `SemEngine` `ComponentManager`
per barrier. Case lifecycle workflows SHALL register before `rule.RegisterWith` binds the manager.
Barriers SHALL start in dependency order and stop in reverse order without calling component
lifecycle methods directly.

#### Scenario: Cross-barrier and offline composition validation fails before activation
- **WHEN** `composition.Validate` reports a config, port, or ownership finding, or a required
  cross-barrier port has no exact provider
- **THEN** the composition root refuses startup before any barrier starts

#### Scenario: A later barrier fails to start
- **WHEN** a barrier fails after earlier barriers have started successfully
- **THEN** the coordinator stops every started barrier exactly once in reverse dependency order

### Requirement: Runtime ports, readiness, and storage resolution are exact
Components SHALL declare `SemEngine` typed ports; `graph-ingest` and `graph-index` SHALL declare
owned buckets via `DeclarePorts` without `ports.outputs`. The rule processor SHALL watch
`ENTITY_STATES` via one `kv-watch` input (no `entity_watch_buckets`) and scope rules by
`entity.pattern`. Readiness SHALL require `GRAPH_STATUS` and a newer ready, bootstrap-complete
`GRAPH_STATUS/rule.<pack_id>`. Logical `objectstore` SHALL bind once with zero legacy shims.

#### Scenario: A strict runtime manifest starts on SemEngine
- **WHEN** `composition.Validate` passes, every required port has one matching provider, graph and
  `GRAPH_STATUS/rule.<pack_id>` readiness are healthy, and logical `objectstore` is registered
  exactly once for the configured physical content bucket
- **THEN** the dependent barriers start using one native `SemEngine` NATS client and payload
  registry without legacy `semstreams` shims, port shapes, or fallback stores

#### Scenario: Storage registration does not match a reference
- **WHEN** the logical `objectstore` provider is missing or duplicated, or content configuration
  names a different logical instance
- **THEN** startup fails before agentic work or content publication begins

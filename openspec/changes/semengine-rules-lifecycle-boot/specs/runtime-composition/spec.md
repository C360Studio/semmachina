## MODIFIED Requirements

### Requirement: Activation barriers use registered upstream component managers
The composition root SHALL validate the combined manifest once with `composition.Validate`,
retaining exact provider and cross-barrier checks it cannot establish, before starting one
`SemEngine` `ComponentManager` per barrier. `lifecycle.Manager` SHALL be bound via
`rule.RegisterWith`, with case workflows registered before rule construction (attached after world
load). Barriers SHALL start in dependency order and stop in reverse order without direct lifecycle
calls.

#### Scenario: Cross-barrier and offline composition validation fails before activation
- **WHEN** `composition.Validate` reports a config, port, or ownership finding, or a required
  cross-barrier port has no exact provider
- **THEN** the composition root refuses startup before any barrier starts

#### Scenario: A later barrier fails to start
- **WHEN** a barrier fails after earlier barriers have started successfully
- **THEN** the coordinator stops every started barrier exactly once in reverse dependency order

### Requirement: Runtime ports, readiness, and storage resolution are exact
Components SHALL declare `SemEngine` typed ports (`graph-ingest`/`graph-index` via `DeclarePorts`,
no `ports.outputs`). The rule processor SHALL watch `ENTITY_STATES` via one `kv-watch` input,
declare JetStream stage outputs, and scope effective rule patterns to the org/world prefix. Rule
readiness SHALL require manager-started state and a newer ready, bootstrap-complete
`GRAPH_STATUS/rule.<pack_id>`. Logical `objectstore` SHALL bind once for both trajectory and
content, with zero legacy shims.

#### Scenario: A strict runtime manifest starts on SemEngine
- **WHEN** `composition.Validate` passes, every required port has one matching provider, graph and
  `GRAPH_STATUS/rule.<pack_id>` readiness are healthy alongside manager-started state, and logical
  `objectstore` is registered once for trajectory and content on the configured physical bucket
- **THEN** the dependent barriers start using one native `SemEngine` NATS client and payload
  registry without legacy `semstreams` shims, port shapes, or fallback stores

#### Scenario: Storage registration does not match a reference
- **WHEN** the logical `objectstore` provider is missing or duplicated, or trajectory/content
  configuration names a different logical instance
- **THEN** startup fails before agentic work or content publication begins

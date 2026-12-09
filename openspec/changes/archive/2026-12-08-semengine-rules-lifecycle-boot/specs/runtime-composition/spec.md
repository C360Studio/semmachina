## MODIFIED Requirements

### Requirement: Activation barriers use registered upstream component managers
The composition root SHALL validate the combined manifest once with `composition.Validate` and
cross-barrier checks before starting any barrier. `StepGraph` and `StepAgentic` SHALL run under
`SemEngine` `ComponentManager`, while `StepRules` SHALL manage its admitted `rule-processor`
barrier directly (`alpha.14` single-manager graph-mutation constraint). Barriers SHALL start in
dependency order and stop in reverse order.

#### Scenario: Cross-barrier and offline composition validation fails before activation
- **WHEN** `composition.Validate` reports a config, port, or ownership finding, or a required
  cross-barrier port has no exact provider
- **THEN** the composition root refuses startup before any barrier starts

#### Scenario: A later barrier fails to start
- **WHEN** a barrier fails after earlier barriers have started successfully
- **THEN** the coordinator stops every started barrier exactly once in reverse dependency order

### Requirement: Runtime ports, readiness, and storage resolution are exact
Components SHALL use `SemEngine` ports (`DeclarePorts`, no `ports.outputs` on `graph-{ingest,index}`);
rules SHALL watch `ENTITY_STATES`, keep JetStream stage outputs, and bind six-position pattern
prefixes to the instance. Graph readiness SHALL use `GRAPH_STATUS`; rule readiness SHALL require
rule-barrier started state and newer `GRAPH_STATUS/rule.<pack_id>` (`state` ready, `Ready` true,
`BootstrapComplete` true). Logical `objectstore` SHALL bind once for trajectory/content; no shims.

#### Scenario: A strict runtime manifest starts on SemEngine
- **WHEN** `composition.Validate` passes, every required port has one matching provider, graph
  foundation readiness from `GRAPH_STATUS` and `GRAPH_STATUS/rule.<pack_id>` (`state` ready,
  `Ready` true, `BootstrapComplete` true) are healthy alongside rule-barrier started state,
  effective six-position rule patterns exclude foreign worlds and non-target entities, and logical
  `objectstore` is registered once for trajectory and content on the configured physical bucket
- **THEN** the dependent barriers start using one native `SemEngine` NATS client and payload
  registry without legacy `semstreams` shims, port shapes, or fallback stores

#### Scenario: Storage registration does not match a reference
- **WHEN** the logical `objectstore` provider is missing or duplicated, or trajectory/content
  configuration names a different logical instance
- **THEN** startup fails before agentic work or content publication begins

## ADDED Requirements

### Requirement: Case lifecycle binds before rule construction and attaches after world load
The composition root SHALL bind the lifecycle manager through `rule.RegisterWith` and register
the case workflow before constructing the rule processor, then attach the imported case after
world load.

#### Scenario: Case lifecycle attaches only after world import with workflow pre-registered
- **WHEN** the composition root prepares the rule processor and later executes `StepWorld` and
  `StepLifecycle`
- **THEN** `rule.RegisterWith` receives a `lifecycle.Manager` that already has the case workflow
  registered, and `StepLifecycle` attaches the imported case entity without re-registering the
  workflow

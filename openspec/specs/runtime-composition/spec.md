# runtime-composition Specification

## Purpose
TBD - created by archiving change semstreams-beta160-migration. Update Purpose after archive.
## Requirements
### Requirement: Beta.160 adoption uses isolated fresh storage
SemMachina SHALL start beta.160 only against newly provisioned NATS storage whose identity is
recorded independently from the beta.159 deployment. The beta.159 application and storage SHALL
remain one untouched rollback unit. Discovery of retained state on the intended beta.160 storage
SHALL stop adoption without deleting, reseeding, or interpreting that state.

#### Scenario: Retained state blocks adoption
- **WHEN** the beta.160 preflight discovers retained deployed state on its intended NATS storage
- **THEN** startup stops before materialization, and the operator opens a separate owner-reviewed
  migration or recovery design instead of wiping or converting the state

#### Scenario: Rollback preserves release boundaries
- **WHEN** the green beta.160 stack fails before or after traffic moves
- **THEN** rollback stops the green stack and selects the complete beta.159 application and its
  original storage without opening beta.160-created state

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

### Requirement: Owned bounded persona runner
SemMachina SHALL run personas via an in-process bounded runner on `SemEngine` rather than legacy
`semstreams` agentic packages. The runner SHALL consume `agent.task.*` on `AGENT` via one explicit
durable consumer, enforce each task's single-tool allowlist and immutable injected metadata, cap
iterations at `min(task.MaxIterations, runnerCeiling)`, emit an attributable spend event per model
call, and publish `LoopFailedEvent` before acknowledging any terminal failure or cap exhaustion.

#### Scenario: Bounded persona runner isolates tools and attributes spend
- **WHEN** a persona task executes through the owned runner against a configured model endpoint
- **THEN** only the task's declared terminal tool is advertised and dispatchable, engine-injected
  turn metadata is stamped onto the tool call, and an attributable model-call spend event is
  published on `agent.spend.<role>` for each model HTTP round-trip

#### Scenario: Cap exhaustion publishes LoopFailedEvent before ack
- **WHEN** a persona exhausts its iteration budget without a successful terminal tool exit
- **THEN** the runner publishes a `LoopFailedEvent` carrying `reason: "max_iterations"` and the
  task's injected turn metadata to `agent.failed.<loop_id>` before acknowledging the task on `AGENT`

### Requirement: World-scoped persona fragment store
World-authored persona fragments SHALL be stored in a world-scoped NATS KV bucket
(`PERSONAS_<world_ns>`) rather than a broker-global `PERSONAS` bucket. Persona records SHALL be
strictly decoded with unknown fields rejected and SHALL declare at least one target role, with zero
fallback reads from legacy broker-global storage.

#### Scenario: Persona fragments are isolated per world namespace
- **WHEN** two world instances seed persona fragments on the same broker
- **THEN** each instance writes to and reads from its own `PERSONAS_<world_ns>` KV bucket without
  overwriting or reading the other world's voice fragments

### Requirement: Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
`cmd/bellweather-surface-stack` SHALL compose `SemEngine` `graph-query` (Tier 0 defaults) and
`graph-gateway` in one `SemEngine` `ComponentManager` registered on `service.Manager` (started
`config.Manager`, resolved `Platform`) over `nats:2.15.3-alpine`, discovering the single
`RegisterHTTPHandlers(string, *http.ServeMux)` gateway and mounting `/graphql` on explicit loopback.
Zero `github.com/c360studio/semstreams` imports or `go.mod`/`go.sum` entries SHALL remain.

#### Scenario: Bellweather read surface boots strictly on SemEngine
- **WHEN** `cmd/bellweather-surface-stack` composes `graph-query` and `graph-gateway` on
  `SemEngine` against `nats:2.15.3-alpine`
- **THEN** `ComponentManager` validates the `graph_queries` port pair, `service.Manager` discovers
  exactly one `RegisterHTTPHandlers(string, *http.ServeMux)` gateway, a real `POST` to the
  configured loopback `/graphql` path passes `entitiesByPrefix` and unfiltered `pathSearch`
  readiness probes, and `__schema` introspection returns HTTP 400

#### Scenario: Repository contains zero legacy semstreams dependencies
- **WHEN** the module graph and Go sources are inspected after the surface cutover
- **THEN** zero `github.com/c360studio/semstreams` imports, `go.mod` requirements, `replace`
  workarounds, or `go.sum` entries remain anywhere in the repository


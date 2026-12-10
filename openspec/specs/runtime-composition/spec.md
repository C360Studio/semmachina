# runtime-composition Specification

## Purpose
Defines SemMachina's runtime composition on `SemEngine v0.1.0-alpha.15` and NATS `2.15.3`: initial
fresh-storage verification and durable restarts, activation barriers, exact port/readiness/storage
resolution, case lifecycle binding, owned bounded persona execution, world-scoped persona storage,
and strict read-surface GraphQL composition.
## Requirements
### Requirement: SemEngine adoption uses isolated fresh storage
For initial greenfield deployment, SemMachina SHALL verify the intended NATS `2.15.3` storage is
fresh. If it contains unexpected state, startup SHALL stop before materialization and preserve it
for investigation. Restart an existing deployment against its own recorded storage.

#### Scenario: Unexpected state blocks initial greenfield deployment
- **WHEN** initial deployment preflight discovers unexpected state on the intended NATS `2.15.3`
  storage
- **THEN** startup stops before materialization and preserves the storage for investigation without
  deleting, reseeding, or interpreting it

#### Scenario: Existing deployment restarts against its own recorded storage
- **WHEN** an existing `SemEngine` deployment restarts after shutdown or a crash
- **THEN** it restarts against its own recorded NATS `2.15.3` storage so durable world and turn
  state recover in place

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
SemMachina SHALL run personas via an in-process bounded runner on `SemEngine` (not `semstreams`).
It SHALL consume `agent.task.*` on `AGENT` via one durable consumer, enforce the single-tool
allowlist, immutable metadata, and role-required turn/entity identity before model dispatch, cap
iterations at `min(task.MaxIterations, runnerCeiling)`, emit attributable spend per model call,
and publish `LoopFailedEvent` before acking terminal failure or cap exhaustion.

#### Scenario: Bounded persona runner isolates tools and attributes spend
- **WHEN** a persona task executes through the owned runner against a configured model endpoint
- **THEN** only the task's declared terminal tool is advertised and dispatchable, engine-injected
  turn metadata is stamped onto the tool call, and an attributable model-call spend event is
  published on `agent.spend.<role>` for each model HTTP round-trip

#### Scenario: Malformed persona task lacking turn identity incurs zero model spend
- **WHEN** a broker-delivered persona task lacks required turn or role identity metadata
- **THEN** `HandleTask` terminates the delivery permanently at intake with zero model provider
  requests and zero emitted `ModelCallEvent` records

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

### Requirement: Durable consumers stop on lost delivery ownership
Durable consumers using `ConsumeDeliveryWithHeartbeat` (`graphio.DurableConsumer`, `persona.Runner`)
SHALL inspect `DeliveryResult.OwnerStopRequired()`. When true, the consumer SHALL fence that
subscription before its callback returns so any delivery arriving before handle publication stays
unsettled without entering work, stop that handle as soon as available, and log stream, consumer,
and `result.Err()` once, while keeping ordinary retries and other subscriptions running.

#### Scenario: Heartbeat or metadata loss fences and stops the affected subscription
- **WHEN** `ConsumeDeliveryWithHeartbeat` returns `DeliveryResult` with `OwnerStopRequired() == true`
- **THEN** that specific subscription is fenced before its callback returns, any delivery reaching
  it before the native handle becomes available stays unsettled without entering application work,
  the handle stops as soon as available, stream, consumer, and `result.Err()` are logged once, and
  other subscriptions (including later bindings of the same durable) remain running

#### Scenario: Ordinary retry keeps the durable consumer lane running
- **WHEN** a durable consumer handler returns a retryable error (`DeliveryDecisionRetry`)
- **THEN** `OwnerStopRequired()` is false and the subscription lane remains active for subsequent
  deliveries

### Requirement: Read surface derives readiness, required keys, and optional case diagnostics from the loaded world package
`cmd/bellweather-surface-stack` SHALL default `-world` and `-config` to Bellweather, validate the
selected config's required `api_key_env` keys at paid startup, complete the existing GraphQL probe
against the active scene's resolved location before advertising readiness (emitting non-secret
`player_id`, `world_template`, and `readiness_location_id`), and check `mystery.case` diagnostics
when present while skipping that check otherwise (`"case_phase": null`).

#### Scenario: Bellweather mystery package derives its active scene location and enforces case diagnostics
- **WHEN** `cmd/bellweather-surface-stack` loads `fixtures/worlds/bellweather-maze` with its default
  configuration
- **THEN** GraphQL readiness resolves `fete-green-place` from the active `fete-green` scene's
  `scene.location.current` triple (not a hardcoded constant), the ready manifest emits the derived
  `player_id`, `world_template: "bellweather-maze"`, and `readiness_location_id`, and `GET /ready`
  and `GET /turns/{turnID}` enforce the `mystery.case` lifecycle phase invariant

#### Scenario: Non-mystery world package boots through the read surface without mystery.case diagnostics
- **WHEN** `cmd/bellweather-surface-stack` loads a non-mystery world package such as
  `fixtures/worlds/starter` (`pkg.Mystery == nil`), including with a config declaring a non-Gemini
  `api_key_env` while `GEMINI_API_KEY` is absent
- **THEN** paid startup validates only the selected config's required `api_key_env` keys, the
  existing GraphQL probe completes against `gatehouse-place` before readiness is advertised, the
  ready manifest emits `world_template: "starter"`, `player_id`, and `readiness_location_id`,
  `GET /ready` skips the mystery case check and returns HTTP `200` `{"ready":true}`, and
  `GET /turns/{turnID}` returns `"case_phase":null` accepted by the surface turn diagnostic consumer


## ADDED Requirements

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

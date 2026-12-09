## ADDED Requirements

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

## MODIFIED Requirements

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

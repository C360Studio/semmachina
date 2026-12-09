# Honor Lost Delivery-Ownership Stop Signals and Validate Persona Turn Identity

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:56f0d49ef179

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Fence and stop durable subscriptions immediately on lost delivery ownership.** Triggered when a durable consumer loses its delivery lease or receives unusable delivery metadata. That subscription is fenced before its callback returns so any subsequent delivery arriving before startup finishes stays unsettled and never runs application work, the subscription handle stops as soon as available, and the failure is logged once with stream, consumer, and aggregate error, while ordinary retries and other subscriptions keep running.
- **Reject persona tasks missing required role and turn identity before any model call.** Triggered when a queued persona task arrives without the turn or role identity metadata required by its role. The runner rejects the task permanently at intake before contacting any model provider, preventing unattributed model spend while keeping valid tasks unchanged.

## Why

Whole-repository review #25 (`review/whole/2026-12-09-cdc430c`) found two runtime consumer/dispatch boundary defects tracked in issue #26:

1. `internal/graphio/durable.go:73` and `internal/persona/runner.go:250` discard the `DeliveryResult` returned by `natsclient.ConsumeDeliveryWithHeartbeat`. When a delivery heartbeat fails or server delivery metadata is unavailable, `SemEngine` sets `OwnerStopRequired()` and leaves the message unsettled, yet both callers leave the subscription lane running.
2. `internal/persona/runner.go:294` validates `TaskMessage` shape, role, and terminal tool before calling the model provider, but does not validate the turn/role identity metadata required by that persona role. A malformed broker delivery can invoke the model and emit an unattributed `ModelCallEvent` (violating M7) before failing inside the terminal tool executor.

## What Changes

- Add one small internal bind/stop helper in `internal/graphio` shared by `DurableConsumer.ConsumeDurable` (`internal/graphio/durable.go`) and `Runner.Start` (`internal/persona/runner.go`) that checks `DeliveryResult.OwnerStopRequired()`, fences that specific subscription before the callback returns (leaving any pre-handle-publication delivery unsettled without entering `ConsumeDeliveryWithHeartbeat` or work), stops the handle as soon as available, logs stream, consumer, and `result.Err()` once, and leaves ordinary retries and other subscriptions running.
- Validate role-required turn/entity identity metadata (`CaseIdentityFrom`, `CompanionIdentityFrom`, or `IdentityFrom`, plus `BandFrom` where required) in `Runner.validateTaskBoundary` before any model provider dispatch so malformed deliveries terminate permanently with zero model requests.
- Add unit and real-NATS integration tests (including second-callback-before-handle-publish ordering) plus non-destructive `task mutate:check` verification for both guards.

## Track

`design`: adds a `runtime-composition` Requirement and modifies durable JetStream consumer ack/stop-lane behavior in `internal/graphio/durable.go` and `internal/persona/runner.go`.

## Non-goals

- Changing `SemEngine` upstream `natsclient.ConsumeDeliveryWithHeartbeat` semantics (all required primitives already exist in `semengine@v0.1.0-alpha.15`).
- Adding new lane-stop notification/option APIs (`DurableOption`, `OnLaneStop`) or automatic lane restart/supervision loops.
- Changing `TaskMessage` wire format or `payload.TaskMessage.Validate()` for non-runner callers.

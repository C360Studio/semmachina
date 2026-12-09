# Honor Lost Delivery-Ownership Stop Signals and Validate Persona Turn Identity

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Stop durable subscription lanes immediately on lost delivery ownership.** Triggered when a durable consumer loses its delivery lease or receives unusable delivery metadata. The affected subscription stops right away and logs and reports the failure cause instead of continuing to pull messages after ownership loss, while ordinary retryable work errors keep the subscription running normally.
- **Reject persona tasks missing required role and turn identity before any model call.** Triggered when a queued persona task arrives without the turn or role identity metadata required by its role. The runner rejects the task permanently at intake before contacting any model provider, preventing unattributed model spend while keeping valid tasks unchanged.

## Why

Whole-repository review #25 (`review/whole/2026-12-09-cdc430c`) found two runtime consumer/dispatch boundary defects tracked in issue #26:

1. `internal/graphio/durable.go:73` and `internal/persona/runner.go:250` discard the `DeliveryResult` returned by `natsclient.ConsumeDeliveryWithHeartbeat`. When a delivery heartbeat fails or server delivery metadata is unavailable, `SemEngine` sets `OwnerStopRequired()` and leaves the message unsettled, yet both callers leave the subscription lane running.
2. `internal/persona/runner.go:294` validates `TaskMessage` shape, role, and terminal tool before calling the model provider, but does not validate the turn/role identity metadata required by that persona role. A malformed broker delivery can invoke the model and emit an unattributed `ModelCallEvent` (violating M7) before failing inside the terminal tool executor.

## What Changes

- Honor `DeliveryResult.OwnerStopRequired()` in both `internal/graphio/durable.go` and `internal/persona/runner.go`, stopping the affected subscription lane safely (including if triggered before consumer setup returns), surfacing the cause via structured error logging and an optional lane-stop callback, and keeping the lane running on ordinary `Ack`, `Retry`, and `Terminate` decisions.
- Validate role-required turn/entity identity metadata (`IdentityFrom`, plus `BandFrom`, `CaseIdentityFrom`, or `CompanionIdentityFrom` per `Spec`) in `Runner.validateTaskBoundary` before any model provider dispatch so malformed deliveries terminate permanently with zero model requests.
- Add unit and real-NATS integration tests plus non-destructive `task mutate:check` verification for both guards.

## Track

`design`: adds a `runtime-composition` Requirement and modifies durable JetStream consumer ack/stop-lane behavior in `internal/graphio/durable.go` and `internal/persona/runner.go`.

## Non-goals

- Changing `SemEngine` upstream `natsclient.ConsumeDeliveryWithHeartbeat` semantics (all required primitives already exist in `semengine@v0.1.0-alpha.15`).
- Removing `DurableConsumer` (`// shortcut:` tracked for later cleanup) or adding automatic lane restart/supervision loops.
- Changing `TaskMessage` wire format or `payload.TaskMessage.Validate()` for non-runner callers.

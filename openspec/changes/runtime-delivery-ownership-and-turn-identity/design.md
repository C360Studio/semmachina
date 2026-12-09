# Design: Honor Lost Delivery-Ownership Stop Signals and Validate Persona Turn Identity

## Context

Verified in this session against `semengine@v0.1.0-alpha.15` in `GOMODCACHE` and this worktree (`cdc430c`):

- `semengine@v0.1.0-alpha.15/natsclient/delivery_settlement.go:224-263,310-384,402-434`: `ConsumeDeliveryWithHeartbeat` returns `DeliveryResult`. `OwnerStopRequired()` (`:249`) is `true` when `msg.InProgress()` fails (cancels/joins work, wraps `ErrHeartbeatFailed`, leaves message unsettled, `:359-365`), when server delivery metadata is missing/nil/zero (`DeliveryMetadataUnavailableError`, `:321-330,377-384`), or on quarantine/panic/invalid decision (`:315-320,339-348,394-407`). Ordinary `Ack`, `Retry`, and `Terminate` return `OwnerStopRequired() == false`.
- `semengine@v0.1.0-alpha.15/natsclient/owned_delivery.go:116-169,216-231`: `ConsumeInternalStreamWithConfig` runs callbacks on one goroutine per subscription; calling `handle.Stop()` stops further delivery without deadlocking the active callback, and the ownership goroutine releases the durable claim once the active callback returns.
- `internal/graphio/durable.go:24-87`: `DurableConsumer.ConsumeDurable` calls `_ = natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)` (`:73`), discarding `DeliveryResult` and leaving the lane active on ownership loss. Callers include `internal/boot/engine.go:555` (`turn`, `stage`, `ledger`, `egress`, `caseflow`, `accusation`, `knowledge`) and `internal/testinfra/harness.go:279`.
- `internal/persona/runner.go:225-274`: `Runner.Start` calls `_ = natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)` (`:250`), discarding `DeliveryResult`.
- `internal/persona/runner.go:279-322,711-724`: `HandleTask` and `ExecuteTask` call `validateTaskBoundary(task)` (`:294`), which calls `task.Validate()` (`internal/payload/agentic.go:72`) and checks role/tool/tool-choice, but never validates `task.Metadata`. Missing turn metadata reaches `invokeModel` and emits `ModelCallEvent` with empty `TurnID`/`TurnEntityID` (`:714-715`).
- `internal/persona/identity.go:166-249` and `internal/persona/spec.go:142-146,383-410`: `IdentityFrom`, `CaseIdentityFrom`, `CompanionIdentityFrom`, and `BandFrom` already enforce the exact per-role metadata contracts checked by `VerdictExecutor`, `NarrationExecutor`, `CaseDecisionExecutor`, and `companion.Executor`.

## Goals / Non-Goals

- **Goals:** Stop the affected durable consumer lane and surface the cause whenever `ConsumeDeliveryWithHeartbeat` reports `OwnerStopRequired()`, without stopping on ordinary retries or terminating clean shutdowns; reject persona tasks missing required role/turn identity metadata in `validateTaskBoundary` before any model call so malformed deliveries incur zero LLM spend; prove both guards with unit tests, real-NATS integration tests, and `task mutate:check`.
- **Non-Goals:** Upstream `SemEngine` changes; automatic consumer recreation/supervision; altering `payload.TaskMessage.Validate()` or wire schemas.

## Decisions

### D1. Stop-lane handling on `DeliveryResult.OwnerStopRequired()`
- **Option A (Recommended):** Introduce a small per-lane stop coordinator in both `graphio.DurableConsumer` and `persona.Runner` that bridges the race between callback invocation and `ConsumeInternalStreamWithConfig` returning its handle: if `result.OwnerStopRequired()` is true, mark the lane stopped, call `handle.Stop()` immediately if already bound (or immediately upon setup return if triggered mid-startup), remove the lane from the active handle map/field, log a structured `slog.Error` with stream/consumer/decision/cause, and invoke an optional callback (`graphio.WithOnLaneStop` / `RunnerConfig.OnLaneStop`). Keep the lane running whenever `!result.OwnerStopRequired()` (including `DeliveryDecisionRetry` and `DeliveryDecisionTerminate`).
  - *Cost:* ~45 LOC per site; zero breaking signature changes (`NewDurableConsumer(client, opts...)`, optional `RunnerConfig.OnLaneStop`).
  - *Blast radius:* `internal/graphio/durable.go`, `internal/persona/runner.go`, plus new tests.
  - *Forecloses:* Nothing; future supervision can subscribe to `OnLaneStop`.
- **Option B:** Close the entire `natsclient.Client` on any single consumer's `OwnerStopRequired()`.
  - *Cost:* Tears down unrelated healthy consumers and KV watchers across the whole engine.
  - *Forecloses:* Per-lane fault isolation required by issue #26 ("stopping the affected subscription lane").
- **Adopter seam:** Existing callers of `NewDurableConsumer(client)` and `persona.NewRunner(cfg)` get automatic stop-on-ownership-loss and structured error logging with zero changes; callers that want programmatic notification pass `WithOnLaneStop` / `OnLaneStop`.

### D2. Pre-dispatch persona identity validation placement
- **Option A (Recommended):** Validate role-required metadata inside `Runner.validateTaskBoundary` (`internal/persona/runner.go:294`) using `identity.go`'s existing `IdentityFrom`, `CaseIdentityFrom` (`spec.NeedsCase`), `CompanionIdentityFrom` (`spec.NeedsCompanion`), and `BandFrom` (`spec.NeedsBand`). In `HandleTask`, `validateTaskBoundary` failures already return `natsclient.TerminateDelivery(...)` (`PermanentDeliveryError`), terminating malformed deliveries with zero model calls and zero `ModelCallEvent` spend; direct `ExecuteTask` calls also reject before `reserveOrLoadSlot` or `initProvider`.
  - *Cost:* ~20 LOC reusing existing `identity.go` helpers; single source of truth shared with terminal tool executors.
  - *Blast radius:* `internal/persona/runner.go` and `internal/persona/*_test.go`.
  - *Forecloses:* Nothing; `payload.TaskMessage` remains a role-agnostic wire type.
- **Option B:** Require turn metadata inside `payload.TaskMessage.Validate()`.
  - *Cost:* Couples `internal/payload` to persona role metadata keys and role-specific requirements (`NeedsCase`/`NeedsCompanion`/`NeedsBand`), risking import cycles or duplicated rules.
  - *Forecloses:* Role-specific validation without duplicating `Spec` flags in `internal/payload`.
- **Adopter seam:** Any producer publishing onto `agent.task.*` must stamp the role's injected identity metadata (as `Spec.Task` already does); tasks missing it are permanently terminated at runner intake with zero model spend.

## Risks / Trade-offs

- **Startup race if a message triggers stop before `ConsumeInternalStreamWithConfig` returns:** Mitigated by the per-lane mutex/stopped flag so `handle.Stop()` runs immediately once `ConsumeInternalStreamWithConfig` returns and the stopped handle is never retained as active.
- **Existing unit tests constructing raw `TaskMessage`:** Checked `internal/persona/runner_integration_test.go:1639-1666` (all negative boundary cases) and `internal/persona/failure_internal_test.go:133` (calls `buildSpendEvents` directly, not `validateTaskBoundary`); legitimate runner tests build tasks via `Spec.Task(...)`.

## Migration Plan

1. Add per-lane stop handling and `DurableOption` (`WithLogger`, `WithOnLaneStop`) to `internal/graphio/durable.go` with unit tests for heartbeat failure, metadata loss, and ordinary retry.
2. Add per-lane stop handling (`RunnerConfig.OnLaneStop`) and role/turn identity validation in `Runner.validateTaskBoundary` in `internal/persona/runner.go`, with unit and real-NATS integration tests covering both guards.
3. Run `task mutate:check` on both guards, `task verify`, and `task default`; archive after approving review record.

## Open Questions

- None blocking beyond D1–D2 (approving `proposal.md` accepts each recommended option).

# Design: Honor Lost Delivery-Ownership Stop Signals and Validate Persona Turn Identity

## Context

Verified in this session against `semengine@v0.1.0-alpha.15` in `GOMODCACHE` and this worktree (`cdc430c`):

- `semengine@v0.1.0-alpha.15/natsclient/delivery_settlement.go:224-263,310-384,402-434`: `ConsumeDeliveryWithHeartbeat` returns `DeliveryResult`. `OwnerStopRequired()` (`:249`) is `true` when `msg.InProgress()` fails (cancels/joins work, wraps `ErrHeartbeatFailed` in `controlErr`, leaves message unsettled, `:359-365` — note semantic `Cause()` can be nil while `Err()` carries the heartbeat failure), when server delivery metadata is missing/nil/zero (`DeliveryMetadataUnavailableError`, `:321-330,377-384`), or on quarantine/panic/invalid decision (`:315-320,339-348,394-407`). Ordinary `Ack`, `Retry`, and `Terminate` return `OwnerStopRequired() == false`.
- `semengine@v0.1.0-alpha.15/natsclient/owned_delivery.go:116-169,216-231`: `ConsumeInternalStreamWithConfig` runs callbacks on one goroutine per subscription; `handle.Stop()` stops further delivery without deadlocking the active callback, and the ownership goroutine releases the durable claim once the active callback returns. However, a second callback can enter after a first callback returns and before setup publishes the returned handle.
- `internal/graphio/durable.go:24-87`: `DurableConsumer.ConsumeDurable` calls `_ = natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)` (`:73`), discarding `DeliveryResult`. `internal/persona/verdict.go:17` already imports `internal/graphio`.
- `internal/persona/runner.go:225-274`: `Runner.Start` calls `_ = natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)` (`:250`), discarding `DeliveryResult`. `Runner` already holds `r.logger`.
- `internal/persona/runner.go:279-322,711-724`: `HandleTask` and `ExecuteTask` call `validateTaskBoundary(task)` (`:294`), which calls `task.Validate()` (`internal/payload/agentic.go:72`) and checks role/tool/tool-choice, but never validates `task.Metadata`. Missing turn metadata reaches `invokeModel` and emits `ModelCallEvent` with empty `TurnID`/`TurnEntityID` (`:714-715`).
- `internal/persona/identity.go:166-249` and `internal/persona/spec.go:142-146,383-410`: `IdentityFrom`, `CaseIdentityFrom` (calls `IdentityFrom`), `CompanionIdentityFrom` (calls `IdentityFrom`), and `BandFrom` already enforce the exact per-role metadata contracts checked by `VerdictExecutor`, `NarrationExecutor`, `CaseDecisionExecutor`, and `companion.Executor`.

## Goals / Non-Goals

- **Goals:** Fence and stop the affected subscription and log `stream`, `consumer`, and `result.Err()` once whenever `ConsumeDeliveryWithHeartbeat` reports `OwnerStopRequired()`, without stopping on ordinary retries or affecting other subscriptions; reject persona tasks missing required role/turn identity metadata in `validateTaskBoundary` before any model call so malformed deliveries incur zero LLM spend; prove both guards with unit tests, real-NATS integration tests, and `task mutate:check`.
- **Non-Goals:** Upstream `SemEngine` changes; new notification/option APIs (`DurableOption`, `OnLaneStop`); automatic consumer recreation/supervision; altering `payload.TaskMessage.Validate()` or wire schemas.

## Decisions

### D1. Shared internal bind/stop helper for `DeliveryResult.OwnerStopRequired()`
- **Option A (Recommended):** Add one small internal bind/stop helper in `internal/graphio` used by both `DurableConsumer.ConsumeDurable` (passing `slog.Default()`) and `Runner.Start` (passing `r.logger`). At both consumption sites, when `OwnerStopRequired()` is true, fence that specific subscription before its callback returns. Any delivery reaching it before the native handle becomes available sees the fence at callback entry, stays unsettled, and never enters `ConsumeDeliveryWithHeartbeat` or application work. Stop that handle as soon as available. Log `stream`, `consumer`, and `result.Err()` once (since heartbeat failure lives in `result.Err()` even when semantic `Cause()` is nil). When `OwnerStopRequired()` is false, keep serving. Leave other subscriptions, including later bindings of the same durable, running; normal stop/replacement retires any stopped handle.
  - *Cost:* ~45 LOC in one shared helper; zero new option/callback APIs and zero breaking signature changes.
  - *Blast radius:* `internal/graphio/durable.go`, `internal/persona/runner.go`, plus new tests.
  - *Forecloses:* Nothing; future supervision can be added when a caller exists.
- **Option B:** Close the entire `natsclient.Client` on any single consumer's `OwnerStopRequired()`, or duplicate stop-handling with new notification callbacks at both sites.
  - *Cost:* Client close breaks per-lane isolation; unrequested callbacks (`DurableOption`/`OnLaneStop`) add API surface with no caller.
  - *Forecloses:* Minimal Ponytail surface and per-subscription isolation.
- **Adopter seam:** Existing callers of `NewDurableConsumer(client)` and `persona.NewRunner(cfg)` get automatic per-subscription fencing, stop-on-ownership-loss, and single structured `slog.Error` logging with zero caller changes.

### D2. Pre-dispatch persona identity validation placement
- **Option A (Recommended):** Validate role-required metadata inside `Runner.validateTaskBoundary` (`internal/persona/runner.go:294`) by selecting the role's existing identity reader (`CaseIdentityFrom` when `spec.NeedsCase`, `CompanionIdentityFrom` when `spec.NeedsCompanion`, otherwise `IdentityFrom`) and checking `BandFrom` when `spec.NeedsBand`. In `HandleTask`, `validateTaskBoundary` failures already return `natsclient.TerminateDelivery(...)` (`PermanentDeliveryError`), terminating malformed deliveries with zero model calls and zero `ModelCallEvent` spend; direct `ExecuteTask` calls also reject before `reserveOrLoadSlot` or `initProvider`.
  - *Cost:* ~20 LOC reusing existing `identity.go` helpers; single source of truth shared with terminal tool executors.
  - *Blast radius:* `internal/persona/runner.go` and `internal/persona/*_test.go`.
  - *Forecloses:* Nothing; `payload.TaskMessage` remains a role-agnostic wire type.
- **Option B:** Require turn metadata inside `payload.TaskMessage.Validate()`.
  - *Cost:* Couples `internal/payload` to persona role metadata keys and role-specific requirements (`NeedsCase`/`NeedsCompanion`/`NeedsBand`), risking import cycles or duplicated rules.
  - *Forecloses:* Role-specific validation without duplicating `Spec` flags in `internal/payload`.
- **Adopter seam:** Any producer publishing onto `agent.task.*` must stamp the role's injected identity metadata (as `Spec.Task` already does); tasks missing it are permanently terminated at runner intake with zero model spend.

## Risks / Trade-offs

- **Second callback before handle publication:** A single callback goroutine prevents concurrent overlap, but can invoke a second callback after the first returns and before setup publishes the handle. Checking the subscription fence at callback entry before calling `ConsumeDeliveryWithHeartbeat` closes this window and will be tested explicitly.
- **Existing unit tests constructing raw `TaskMessage`:** Checked `internal/persona/runner_integration_test.go:1639-1666` (all negative boundary cases) and `internal/persona/failure_internal_test.go:133` (calls `buildSpendEvents` directly, not `validateTaskBoundary`); legitimate runner tests build tasks via `Spec.Task(...)`.

## Migration Plan

1. Add the shared per-subscription heartbeat bind/stop helper in `internal/graphio/durable.go` and wire `DurableConsumer.ConsumeDurable` (`slog.Default()`) and `Runner.Start` (`r.logger`) to it, with unit and integration tests covering heartbeat failure (including nil semantic `Cause()`), metadata loss, second-callback-before-handle-publish ordering, ordinary retry, and isolation of other/rebound subscriptions.
2. Add role/turn identity validation in `Runner.validateTaskBoundary` (`internal/persona/runner.go:294-322`) with tests across all four persona roles proving zero model calls, zero spend events on malformed tasks, and preserved M7 spend attribution on valid tasks.
3. Run `task mutate:check` on both guards, `task verify`, and `task default`; archive after approving review record.

## Open Questions

- None blocking beyond D1–D2 (approving `proposal.md` accepts each recommended option).

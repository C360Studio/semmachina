## 1. Approval

- [x] 1.1 Approve `proposal.md`, `design.md`, and `specs/runtime-composition/spec.md` at the current `spec:queue` digest.

## 2. Durable Consumer Stop-Lane Handling

- [x] 2.1 Implement one shared internal heartbeat bind/stop helper in `internal/graphio/durable.go:41-87` and wire `DurableConsumer.ConsumeDurable` (`slog.Default()`) and `Runner.Start` (`internal/persona/runner.go:225-274`, `r.logger`) to honor `DeliveryResult.OwnerStopRequired()`. When true, fence that specific subscription before the callback returns (so any delivery reaching it before handle publication stays unsettled and never enters `ConsumeDeliveryWithHeartbeat` or application work), stop the handle as soon as available, log stream, consumer, and `result.Err()` once, and leave ordinary retries and other/rebound subscriptions running. Acceptance: unit and real-NATS integration tests cover heartbeat failure (with nil semantic `Cause()`), missing delivery metadata, second-callback-before-handle-publish ordering, ordinary retries, and isolation of other/rebound subscriptions; `task mutate:check` reports `detection`.

## 3. Pre-Dispatch Persona Turn Identity Validation

- [x] 3.1 Validate role-required turn/entity identity metadata (`CaseIdentityFrom`, `CompanionIdentityFrom`, or `IdentityFrom`, plus `BandFrom` where required) in `Runner.validateTaskBoundary` (`internal/persona/runner.go:294-322`) before any model provider dispatch. Acceptance: tests across all four persona roles prove malformed/missing identity deliveries terminate permanently with zero model provider calls and zero `ModelCallEvent` spend while valid deliveries preserve full M7 spend attribution; `task mutate:check` reports `detection`.

## 4. Verify & Close

- [x] 4.1 Run `task verify`, `task mutate:check` on the new guards, and `task default` (including Docker real-infrastructure lanes) with zero skips.
- [x] 4.2 Round-1 review fix (`#issuecomment-7561163860`): gate handle publication with monotonic start generations in `internal/graphio/durable.go` (`DurableConsumer`) and `internal/persona/runner.go` (`Runner`) so a stale start cannot stop or overwrite a replacement handle, verified with controlled overlap tests on both entry points and `task mutate:check` (`verdict: detection`).
- [x] 4.3 Round-1 review fix (`#issuecomment-7561163860`): add real-NATS broker-backed ownership-loss + claim-release + rebind integration test (`TestIntegrationDurableConsumer_StopsReleasesClaimAndRebindsAfterOwnerStop` in `internal/graphio/store_integration_test.go`) driving `OwnerStopRequired() == true` through production `DurableConsumer.ConsumeDurable`.
- [x] 4.4 Round-2 review fix (`#issuecomment-7561710508`): separate issued start generation (`nextGen`/`nextStartGen`) from committed/stopped generation (`publishedGen`/`stopAllGen`) in `internal/graphio/durable.go` and `internal/persona/runner.go` so a failed competing bind never supersedes or stops a healthy consumer, verified with failed-B overlap tests on both entry points and `task mutate:check` (`verdict: detection`).
- [x] 4.5 Archive `openspec/changes/runtime-delivery-ownership-and-turn-identity` to `openspec/changes/archive/<date>-runtime-delivery-ownership-and-turn-identity/` in one docs-only commit after approving review record and before arming auto-merge.

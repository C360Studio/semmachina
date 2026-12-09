## 1. Approval

- [ ] 1.1 Hold: OPEN-Q proposal awaits owner approval. Approve `proposal.md`, `design.md`, and `specs/runtime-composition/spec.md` at the current `spec:queue` digest.

## 2. Durable Consumer Stop-Lane Handling

- [ ] 2.1 Honor `DeliveryResult.OwnerStopRequired()` in `internal/graphio/durable.go:41-87` via a race-safe per-lane stop handle, structured error logging, and optional `WithLogger` / `WithOnLaneStop` options while keeping the lane running on ordinary `Ack`/`Retry`/`Terminate`. Acceptance: unit and integration tests prove heartbeat failure and missing delivery metadata stop the affected lane and report the cause, whereas ordinary retries leave the lane running; `task mutate:check` reports `detection`.
- [ ] 2.2 Honor `DeliveryResult.OwnerStopRequired()` in `internal/persona/runner.go:225-274` with a race-safe per-lane stop handle, structured error logging, and optional `RunnerConfig.OnLaneStop` while keeping the lane running on ordinary retries. Acceptance: unit/integration tests prove ownership loss stops the persona consumer lane and surfaces the cause while ordinary retries continue serving; `task mutate:check` reports `detection`.

## 3. Pre-Dispatch Persona Turn Identity Validation

- [ ] 3.1 Validate role-required turn/entity identity metadata (`IdentityFrom`, plus `CaseIdentityFrom`, `CompanionIdentityFrom`, `BandFrom` per `Spec`) in `Runner.validateTaskBoundary` (`internal/persona/runner.go:294-322`) before any model provider dispatch. Acceptance: tests across all four persona roles prove malformed/missing identity deliveries terminate permanently with zero model provider calls and zero `ModelCallEvent` spend while valid deliveries preserve full M7 spend attribution; `task mutate:check` reports `detection`.

## 4. Verify & Close

- [ ] 4.1 Run `task verify`, `task mutate:check` on the new guards, and `task default` (including Docker real-infrastructure lanes) with zero skips.
- [ ] 4.2 Archive `openspec/changes/runtime-delivery-ownership-and-turn-identity` to `openspec/changes/archive/<date>-runtime-delivery-ownership-and-turn-identity/` in one docs-only commit after approving review record and before arming auto-merge.

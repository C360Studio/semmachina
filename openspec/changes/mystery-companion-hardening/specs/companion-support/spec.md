## MODIFIED Requirements

### Requirement: Hint ladder is deterministic and bounded
Repeated valid hint requests SHALL advance the bond's hint level through
`nudge → connect → next-step` via revision-fenced reconciliation and saturate at `next-step`.
A newly committed runtime knowledge grant for that companion SHALL be the sole hint-ladder reset
to `nudge`, advancing the bond's monotonic reset watermark; duplicate, imported-seed, rejected,
stale, or other-actor grants SHALL NOT reset it. Every hint SHALL cite only companion-known
evidence.

#### Scenario: Three requests climb the ladder
- **WHEN** the player makes three valid hint requests without a reset
- **THEN** the committed companion resolutions use `nudge`, then `connect`, then
  `next-step`

#### Scenario: Additional requests do not reveal the solution
- **WHEN** the player asks again after `next-step`
- **THEN** the ladder stays bounded, and the response cites no evidence outside the
  companion's knowledge projection

#### Scenario: New companion knowledge resets the ladder exactly once
- **WHEN** a new runtime knowledge grant commits for the companion after the ladder reached
  `next-step`
- **THEN** an expected-revision conditional reconcile resets the bond to `nudge` and records the
  grant's monotonic revision watermark, and duplicate, imported-seed, rejected, stale, or
  other-actor deliveries cannot reset an already advanced ladder again

#### Scenario: Concurrent bond update retries safely on revision mismatch
- **WHEN** another write advances the companion bond's KV revision between the authoritative read
  and the conditional hint advance or reset reconcile
- **THEN** `SemEngine` refuses the stale write with `MutationRevisionConflict`, and the authority
  rereads the exact bond and recomputes only a still-valid transition

### Requirement: Companion initiative is capped and idempotent
Automatic companion work SHALL start only from a structured trigger, at most once per turn.
Every triggering rule SHALL declare a nonzero iteration cap and a silent exhaust path that bond
or component bounds SHALL NOT bypass. The persona runner SHALL durably bind
`TaskID → LoopID → initial RequestID` before initial model dispatch, persist responses and
deterministic spend IDs, and converge across crashes on at most one initial provider call and
one committed resolution.

#### Scenario: Kit intervenes once
- **WHEN** a structured warning trigger lands twice for one turn
- **THEN** at most one companion task and one companion resolution are committed for that
  turn

#### Scenario: Exhaustion is silent and terminal for the stage
- **WHEN** the companion reaches its iteration cap without a valid terminal decision
- **THEN** the companion stage commits a silent resolution and does not stall or retry
  without bound

#### Scenario: Crash recovery reuses the durable claim and persisted response
- **WHEN** the process crashes between companion task delivery, durable identity claim, initial
  request dispatch, response persistence, spend flush, terminal tool commit, or `AGENT` ack
- **THEN** recovery reloads the world-scoped KV dispatch record, reuses the claimed `LoopID` and
  `InitialRequestID` (`Idempotency-Key` and `X-Request-Id`), skips re-invoking the provider once
  a response is persisted, flushes deterministic spend IDs idempotently, and produces at most one
  committed resolution (provider-side dedup of an interrupted in-flight HTTP call depends on the
  provider honoring `Idempotency-Key`)

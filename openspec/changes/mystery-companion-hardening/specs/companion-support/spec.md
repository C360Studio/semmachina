## MODIFIED Requirements

### Requirement: Hint ladder is deterministic and bounded
Repeated valid hint requests SHALL advance the bond's hint level through
`nudge → connect → next-step` via revision-fenced reconciliation preserving the reset watermark,
and saturate at `next-step`. A newly committed runtime knowledge grant for that companion SHALL
be the sole hint-ladder reset to `nudge` with its monotonic revision watermark; authored seeds,
duplicates, rejected, stale, or other-actor grants SHALL NOT reset it. Every hint SHALL cite
only companion-known evidence.

#### Scenario: Three requests climb the ladder
- **WHEN** the player makes three valid hint requests without a reset
- **THEN** the committed companion resolutions use `nudge`, then `connect`, then
  `next-step`

#### Scenario: Additional requests do not reveal the solution
- **WHEN** the player asks again after `next-step`
- **THEN** the ladder stays bounded, and the response cites no evidence outside the
  companion's knowledge projection

#### Scenario: New companion knowledge resets the ladder exactly once
- **WHEN** a committed runtime knowledge grant for the companion (including crash redelivery
  before `turn.knowledge.ref`) has a verified original grant revision exceeding the bond's stored
  watermark and is not an authored seed duplicate for that holder and evidence
- **THEN** an expected-revision conditional reconcile writes `nudge` and the new watermark
  together before `turn.knowledge.ref` is published (even if already at `nudge`), and authored
  seed, duplicate, rejected, stale, or other-actor grants cannot reset the ladder

#### Scenario: Concurrent bond update retries safely on revision mismatch
- **WHEN** another write advances the companion bond's KV revision between the authoritative read
  and a conditional hint advance (which preserves the stored watermark) or reset reconcile
- **THEN** `SemEngine` refuses the stale write with `MutationRevisionConflict`, and the authority
  rereads the bond, revalidates the transition, and retries within the caller's context

### Requirement: Companion initiative is capped and idempotent
Automatic companion work SHALL start only from a structured trigger, at most once per turn.
Every triggering rule SHALL declare a nonzero iteration cap and silent exhaust path that bond
or component bounds SHALL NOT bypass. Before initial companion POST, the persona runner SHALL
atomically reserve the single send in world-scoped durable KV, disable application retries and
redirect following for that POST, persist response and spend pairs before effects, and never
resend an abandoned reservation.

#### Scenario: Kit intervenes once
- **WHEN** a structured warning trigger lands twice for one turn
- **THEN** at most one companion task and one companion resolution are committed for that
  turn

#### Scenario: Exhaustion is silent and terminal for the stage
- **WHEN** the companion reaches its iteration cap without a valid terminal decision
- **THEN** the companion stage commits a silent resolution and does not stall or retry
  without bound

#### Scenario: Crash recovery enforces at most one initial provider call
- **WHEN** the process crashes, receives a same-server 307/308 redirect, or receives a concurrent
  delivery on either side of the initial companion POST against a provider that ignores request
  IDs
- **THEN** only the durable KV reservation winner may send (with application retries and redirect
  following disabled for the initial companion POST while ordinary client behavior is preserved
  elsewhere), saved response and spend replay idempotently using each pending spend's persisted
  `MsgID` and payload, an active send cannot be taken over, and recovery of an abandoned
  reservation without a durable outcome records an indeterminate attempt and exits through the
  bounded failure path without resending (at most one physical POST received across both routes
  and one committed resolution)

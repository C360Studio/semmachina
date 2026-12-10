# Mystery Companion Hardening

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a mystery world has been imported, every game write path refuses to alter the canonical solution or clue classifications, while raw database-level write blocking is split into an upstream engine request so this milestone finishes cleanly instead of stalling on an unreleased engine change.
- When a companion learns a genuinely new piece of evidence during play, their hint ladder resets to the gentlest nudge once using an atomic revision check, while duplicate, rejected, out-of-order, or other-character discoveries leave the ladder alone.
- When the server crashes during a companion evaluation, recovery reloads the saved turn claim and response so the same initial model request identity is reused without sending a second initial model call for that turn.
- Before closing this milestone, we run and record the full no-cost local starter readiness rehearsal and link it from the main guide and operations runbook, keeping any paid live-model browser run strictly separate under explicit operator approval.

## Why

The archived mystery-companion acceptance proves the Bellweather case, epistemic projection, reusable companions, bounded hint progression, and sequential redelivery convergence. After the `SemEngine v0.1.0-alpha.16` cutover, two of the three hardening guarantees — `pkg/projection` revision-fenced hint resets and `SemMachina` persona-layer durable dispatch fencing — are unblocked today, while substrate-level `graph-ingest` protected-predicate rejection does not yet exist in `SemEngine v0.1.0-alpha.16`. Issue #12 also requires recording the Bellweather starter readiness rehearsal on `SemEngine` to close the milestone.

## What Changes

- Prove all four immutable mystery predicates are refused across every `SemMachina` projection contract seam and file a clean upstream `SemEngine` ask for substrate write-seam immutability (Rule M6).
- Wire revision-fenced conditional companion hint resets (`ReconcileAt` + monotonic reset watermark) from `knowledge.Granter` through `companion.Authority` on newly committed companion knowledge grants.
- Add durable world-scoped KV dispatch fencing (`TaskID → LoopID → initial RequestID`), deterministic spend message IDs, and idempotent `modelwire` request headers in `internal/persona`, removing the in-memory `// shortcut:`.
- Execute and record the token-free workstation Bellweather starter readiness rehearsal and update `README.md` and `docs/runbooks/creator-surface.md`.

## Capabilities

### Modified Capabilities

- `mystery-case`: extend package/rule/effect truth protection to cover every `SemMachina` projection contract seam against all four immutable predicates.
- `companion-support`: add revision-fenced knowledge-driven hint reset and crash-safe durable persona dispatch fencing.

## Non-goals

- Hand-roll a local `graph-ingest` proxy or substrate CAS substitute in `SemMachina` (Rule M6).
- Reopen or rerun paid Gemini acceptance unless explicitly authorized by the owner.
- Change hint selection rules, companion voice ownership, initiative caps, or one-world-per-broker MVP scope.

## Classification

Game-repo integration on `SemEngine v0.1.0-alpha.16` (`design` track), plus one split upstream `SemEngine` engine ask for substrate-level immutable-predicate rejection.

# Mystery Companion Hardening

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:cd1c0599c3dc

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a mystery world has been imported, every game write path refuses to alter the canonical solution or clue classifications, while raw database-level write and operator-write blocking is split into an upstream engine request so this milestone finishes cleanly instead of stalling on an unreleased engine change.
- When a companion learns a genuinely new piece of evidence during play, their hint ladder resets to the gentlest nudge once using an atomic revision check and a monotonic watermark preserved across advances, while authored seed knowledge, duplicate, rejected, out-of-order, or other-character discoveries leave the ladder alone.
- When a companion evaluation starts, a durable reservation ensures at most one initial model request is ever sent; if the server crashes after saving the reply, recovery finishes without calling the model again, and if it crashes while the send outcome is unknown, recovery records an indeterminate attempt and exits through the bounded failure path without resending.
- Before closing this milestone, we run and record the full no-cost local starter readiness rehearsal with action-free browser preflight at the candidate revision and link it from the main guide and operations runbook, keeping any paid live-model browser run strictly separate under explicit operator approval.

## Why

The archived mystery-companion acceptance proves the Bellweather case, epistemic projection, reusable companions, bounded hint progression, and sequential redelivery convergence. On `SemEngine v0.1.0-alpha.16`, revision-fenced hint resets (`pkg/projection`) and crash-safe companion dispatch fencing (`internal/persona`) are unblocked today, while substrate-level `graph-ingest` protected-predicate and operator-write enforcement is absent upstream. Issue #12 also requires recording the Bellweather starter readiness rehearsal on `SemEngine` to close the milestone.

## What Changes

- Check every registered birth predicate list and reconcile group against the four immutable mystery predicates, prove refusal and value preservation against real `SemEngine` `graph-ingest`, and file one upstream `SemEngine` issue for write-seam and operator-write protection (Rule M6).
- Wire synchronous, revision-fenced companion hint resets (`ReconcileAt` + monotonic watermark preserved across advances) from `knowledge.Granter` through `companion.Authority` before publishing `turn.knowledge.ref`.
- Add atomic world-scoped KV send reservation, single-attempt initial companion POST (disabling application retries and redirect following for that call), persisted response and spend-pair replay (existing `MsgID` and payload), and no-resend indeterminate failure recovery in `internal/persona`, removing the in-memory `// shortcut:`.
- Run and record the token-free workstation starter readiness rehearsal (`task play -- --check`, action-free `task smoke:surface:preflight`, `task default`) and link it from `README.md` and `docs/runbooks/creator-surface.md`.

## Capabilities

### Modified Capabilities

- `mystery-case`: verify every `SemMachina` birth predicate list and reconcile group excludes the four immutable predicates and rejects protected writes against real `graph-ingest`.
- `companion-support`: add revision-fenced knowledge-driven hint reset with watermark preservation and strict at-most-one-initial-call durable dispatch fencing.

## Non-goals

- Hand-roll a local `graph-ingest` proxy or substrate CAS substitute in `SemMachina` (Rule M6).
- Reopen or rerun paid Gemini acceptance unless explicitly authorized by the owner.
- Change hint selection rules, companion voice ownership, initiative caps, or one-world-per-broker MVP scope.

## Classification

Game-repo integration on `SemEngine v0.1.0-alpha.16` (`design` track), plus one split upstream `SemEngine` engine ask for authoritative write-boundary and operator-write immutability.

# Persona Dispatch Candidate-Bucket Compatibility Decision

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:f987566c30ae

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a world runs on the merged companion dispatch store, only the merged storage format is supported and no runtime migration or fallback is added for buckets left by unmerged development builds; operators with a known unmerged development world either stop new work and finish outstanding deliveries on the matching development build before retiring its dispatch bucket or discard the disposable world and start on fresh storage, while preserving unexpected retained state for investigation and preserving the dispatch bucket on ordinary merged restarts.

## Why

Issue #40 was opened during PR #39 review to decide whether worlds retaining a `PERSONA_DISPATCH_<world_ns>` KV bucket from earlier unmerged PR #39 candidate builds (plain, `enc_`, `sha_` keys and KV `blob_` chunks up to 20 MiB / 40 chunks) require backward-compatible read/migration support after PR #39's Option-2 reset landed uniform 64-hex `sha256(taskID)` keys and `ObjectStore` spills on `main` (`57fbae9`). Prior `main` (`0e3891d`) had no `PERSONA_DISPATCH_<world_ns>` bucket at all, so zero supported upgrades or released worlds hold pre-Option-2 entries.

## What Changes

- Record the settled Option A ruling (PR #42 `#issuecomment-7607723501`) declining runtime migration for unmerged pre-Option-2 PR #39 candidate `PERSONA_DISPATCH_<world_ns>` buckets.
- Update `docs/runbooks/semengine-cutover.md` to document `PERSONA_DISPATCH_<world_ns>` (uniform 64-hex `sha256(taskID)` keys and `ObjectStore` spills), require preserving it on ordinary merged-world restarts and preserving unexpected retained state for investigation, and specify safe retirement for known pre-Option-2 candidate worlds (stop new work and finish outstanding deliveries on the matching candidate before retiring its bucket, or discard the disposable world and start on fresh storage, rather than deleting only the reservation bucket while retaining replayable tasks), leaving `internal/persona/dispatch.go` unchanged.

## Non-goals

- Changing Option-2's uniform 64-hex key layout or manager-owned `ObjectStore` spill format on `main`.
- Modifying `companion.Authority` `Bond.Revision` or `ObjectStore` spill retention accounting (tracked separately in #41).
- Adding upstream `SemEngine` changes (pure game-repo decision and runbook documentation).

## Classification

Game-repo durability boundary decision (`design` track — governs `PERSONA_DISPATCH_<world_ns>` crash-recovery compatibility on `internal/persona/dispatch.go`).

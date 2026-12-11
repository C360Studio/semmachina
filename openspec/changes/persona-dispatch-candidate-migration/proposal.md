# Persona Dispatch Candidate-Bucket Compatibility Decision

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a world starts on the merged companion dispatch store, only the current merged storage format is supported and no runtime migration or fallback is added for buckets left behind by unmerged development builds; operators starting against retained state from an unmerged development build drain or remove that dispatch bucket before upgrade, as documented in the cutover runbook.

## Why

Issue #40 was opened during PR #39 review to decide whether worlds retaining a `PERSONA_DISPATCH_<world_ns>` KV bucket from earlier unmerged PR #39 candidate builds (plain, `enc_`, `sha_` keys and KV `blob_` chunks up to 20 MiB / 40 chunks) require backward-compatible read/migration support after PR #39's Option-2 reset landed uniform 64-hex `sha256(taskID)` keys and `ObjectStore` spills on `main` (`57fbae9`). Prior `main` (`0e3891d`) had no `PERSONA_DISPATCH_<world_ns>` bucket at all, so zero supported upgrades or released worlds hold pre-Option-2 entries.

## What Changes

- Record the owner/judge ruling on pre-Option-2 unmerged candidate `PERSONA_DISPATCH_<world_ns>` compatibility (`design.md` D1 / OQ1).
- Under the recommended option (Option A), document `PERSONA_DISPATCH_<world_ns>` (uniform 64-hex `sha256(taskID)` keys and `ObjectStore` spills) and the unsupported unmerged-candidate bucket boundary in `docs/runbooks/semengine-cutover.md`, keeping `internal/persona/dispatch.go` unchanged.

## Non-goals

- Changing Option-2's uniform 64-hex key layout or manager-owned `ObjectStore` spill format on `main`.
- Modifying `companion.Authority` `Bond.Revision` or `ObjectStore` spill retention accounting (tracked separately in #41).
- Adding upstream `SemEngine` changes (pure game-repo decision and runbook documentation).

## Classification

Game-repo durability boundary decision (`design` track — governs `PERSONA_DISPATCH_<world_ns>` crash-recovery compatibility on `internal/persona/dispatch.go`).

# Design — Persona Dispatch Candidate-Bucket Compatibility Decision

## Context

Verified against `origin/main` (`57fbae9`) in this session:
- **Git provenance (`git log -S PERSONA_DISPATCH_ --oneline`):** Returns only `57fbae9` (PR #39). Base `origin/main` before PR #39 (`0e3891d`) had no `PERSONA_DISPATCH_<world_ns>` bucket; plain, `enc_`, `sha_`, and KV `blob_` chunk formats existed only on unmerged PR #39 candidate commits (`239bab6`..`bdec9c5`).
- **Merged dispatch store (`internal/persona/dispatch.go:29-48, 96-123, 205-234, 318-442, 463-586`):** `dispatchKVKey` (`:463-469`) uniformly maps every non-empty `TaskID` to lowercase 64-hex `sha256(taskID)`. `KVDispatchStore` (`:475-586`) reads and writes only `dispatchKVKey(key)` in `PERSONA_DISPATCH_<world_ns>`, storing inline JSON (`<= 512 KiB`) or spilling oversized responses (`<= 8 MiB`) and metadata (`<= 8 MiB`) to the manager-owned `ObjectStore` (`resp_ref` / `record_ref`). `loadDispatchKVValue` (`:385-442`) decodes only Option-2 records.
- **Runner lookup (`internal/persona/runner.go:515-535, 551-594`):** `lookupDurableDispatch` (`:515-535`) maps `ErrDispatchNotFound` to `hasDurable == false`, causing `executeCompanionTask` (`:551-594`) to reserve the 64-hex key and send a provider POST. Opening a populated pre-Option-2 candidate bucket as fresh would miss legacy keys and could resend.
- **Engine boot (`internal/boot/engine.go:703-729`):** `startAgenticLoop` constructs `persona.NewKVDispatchStore(e.client, e.cfg.WorldNS, e.contentBackend)` (`:707`) with no startup bucket key scan.
- **Cutover runbook (`docs/runbooks/semengine-cutover.md:12-25, 41-54, 68-74`):** Declares greenfield initial deployment on fresh NATS `2.15.3` storage and instructs operators to stop on unexpected retained state, listing `PERSONAS_<world_ns>` (`:20, :72`) but not yet `PERSONA_DISPATCH_<world_ns>`.
- **Canonical spec (`openspec/specs/companion-support/spec.md:89-118`):** Requires durable KV send reservation and replay; does not require upgrading unmerged development buckets.

## Goals / Non-Goals

**Goals:** Settle #40 with an explicit recorded decision on unmerged pre-Option-2 PR #39 candidate `PERSONA_DISPATCH_<world_ns>` buckets, protect `internal/persona/dispatch.go`'s Option-2 simplicity unless candidate migration is truly needed, and document the merged dispatch bucket contract in the cutover runbook.
**Non-Goals:** Re-architect Option-2 dispatch storage, change `companion.Authority` `Bond.Revision` or `ObjectStore` spill retention (#41), or alter `openspec/specs/companion-support/spec.md` unless Option B or C is selected.

## Decisions

### D1 — Pre-Option-2 unmerged candidate `PERSONA_DISPATCH_<world_ns>` compatibility
- **Option A (Recommended — Decline unmerged-candidate runtime migration; document bucket contract):** Keep `internal/persona/dispatch.go` unchanged (uniform 64-hex `sha256(taskID)` keys + `ObjectStore` spills only). Add `PERSONA_DISPATCH_<world_ns>` to `docs/runbooks/semengine-cutover.md` (`:12-25, :68-74`), stating that pre-Option-2 unmerged candidate buckets are unsupported and must be drained or deleted before starting merged `main`. *Cost:* trivial (~10 doc lines, zero Go code or tests). *Blast radius:* `docs/runbooks/semengine-cutover.md` only (zero overlap with #41). *Forecloses:* automatic in-place read/migration of NATS volumes retained from unmerged PR #39 branch builds (`239bab6`..`bdec9c5`).
- **Option B (Fail-closed startup key-shape guard, no legacy decoders):** Add a startup check (`KVDispatchStore.ValidateBucket` called from `internal/boot/engine.go:707-710`) streaming `PERSONA_DISPATCH_<world_ns>` keys via `ListKeys` when the bucket exists and failing boot if any key fails `isLowerHex64`, paired with the runbook note. *Cost:* low-medium (~40-60 LOC + unit/real-NATS tests). *Blast radius:* `internal/persona/dispatch.go`, `internal/boot/engine.go`, `docs/runbooks/semengine-cutover.md`. *Forecloses:* zero-scan startup on large buckets (scans every key on every boot forever), still misses a literal 64-hex `TaskID` or inline `resp_blob` from an unmerged candidate without reading values, and risks turning a transient NATS timeout at boot into a startup failure for healthy worlds.
- **Option C (Full backward-compatible legacy reader/migrator):** Add collision-safe fallback lookup across raw plain (including literal `enc_`/`blob_`/`sha_`), `enc_<base64url>`, and `sha_<sha256>` keys on `Get`/`Create`/`Update`, plus legacy `DispatchRespBlob` KV `blob_<sha256>_<idx>` chunk assembly supporting both untagged `Format == ""` (up to 20 MiB / 40 chunks; Round-5 `12,583,218`-byte / 25-chunk case) and `Format == "wire_v1"` (up to 8 MiB / 16 chunks), verified on real NATS. *Cost:* high (~350-500 LOC production + ~400+ LOC tests). *Blast radius:* `internal/persona/dispatch.go`, `internal/persona/runner.go`, `internal/persona/*_test.go`. *Forecloses:* preserving Option-2's simplified uniform-hash + `ObjectStore` design (re-introduces the exact multi-prefix and KV-chunk machinery deleted in PR #39).
- **Adopter seam:** Operators upgrading from any merged `main` commit (`0e3891d` or `57fbae9+`) or starting fresh storage do nothing and keep strict at-most-one-call recovery. Only an operator who retained a NATS volume from an unmerged pre-Option-2 PR #39 branch hits the gap; if they do nothing, `lookupDurableDispatch` misses legacy keys and can resend a companion POST, so the runbook directs them to drain or delete `PERSONA_DISPATCH_<world_ns>` before running `main`.

## Risks / Trade-offs

- Under Option A, an undocumented or forgotten local NATS volume from an unmerged pre-Option-2 PR #39 build is not automatically detected at runtime. Because no merged `main` commit ever wrote those formats and `semengine-cutover.md` already enforces fresh storage for greenfield deployments and explicit inspection (`nats kv ls`) on unexpected state, carrying permanent runtime complexity or startup scans for ephemeral branch artifacts is unwarranted under Ponytail Step 1.

## Migration Plan

1. Obtain owner/judge ruling on D1 / OQ1 (single approval digest covers `proposal.md` + `design.md`).
2. Under Option A, execute Task 2.1 in `docs/runbooks/semengine-cutover.md`, run `task verify`, obtain independent review, and archive this change.
3. If Option B or Option C is ruled instead, revise `proposal.md`, `design.md`, and `tasks.md` (plus `specs/` if adding requirements) for re-approval before coding.

## Open Questions

- **OQ1 (Owner/judge ruling required):** Should #40 adopt **Option A (Recommended)** — decline runtime migration for unmerged pre-Option-2 PR #39 candidate `PERSONA_DISPATCH_<world_ns>` buckets and document the bucket contract and drain/delete rule in `docs/runbooks/semengine-cutover.md` — or require **Option B** (fail-closed startup key-shape guard, ~40-60 LOC + permanent `ListKeys` scan on every boot) or **Option C** (full multi-prefix + 20 MiB/8 MiB KV chunk reader, ~350-500 LOC + ~400+ LOC tests)? Only operators retaining volumes from unmerged PR #39 commits (`239bab6`..`bdec9c5`) can hit the case; zero supported `main` upgrades are affected.

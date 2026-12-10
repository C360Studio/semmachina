# Design — Mystery Companion Hardening

## Context

Verified against `origin/main` (`0e3891d`) and compiled `github.com/c360studio/semengine v0.1.0-alpha.16`:
- **Canonical truth:** `internal/vocabulary/registration.go:54-94` marks the 4 immutable predicates (`CaseSolutionCulprit`, `CaseSolutionMethod`, `CaseSolutionMotive`, `EvidenceTruthStatusCurrent`) `RuleOpaque`; `internal/world/mystery.go:64-91, 242-253`, `internal/effect/plan.go:364-369`, and `internal/projectioncontract/contracts.go:72-115` exclude them (`internal/graphio/store_integration_test.go:209-278` tests `CaseSolutionCulprit`). In `semengine@v0.1.0-alpha.16`, `vocabulary/registry.go:102-328` has no immutability option, and `processor/graph-ingest/canonical_mutations.go:155-392` + `entity_writes.go:165-301` hardcode immutability only for `EntityIndexingProfile` (`:228-237`), with no domain protected-predicate or operator-write gate.
- **Hint reset:** `semengine@v0.1.0-alpha.16` ships `pkg/projection.ReconcileMutation.ExpectedRevision` (`mutation_types.go:44-56`), `MutationClient.ReadAuthoritative`/`Reconcile` (`mutation_client.go:168-199, 248-260`), and `graph-ingest` revision CAS (`canonical_mutations.go:268-296`). `internal/graphio/store.go:295-316, 560-596` exposes `GetEntityExact`/`ReconcileAt`. `internal/companion/authority.go:41-45, 134-305` still uses unconditional `Reconcile` (`:265, :296`), omits bond revision/watermark, and `ResetHint` (`:277`; `git log -S ResetHint` → `d6b2d3d`) has zero production callers. `internal/knowledge/granter.go:146-215` commits birth-only grants via `CreateEntity`/`GetEntity`; `internal/knowledge/loader.go:142-146` loads only `actorID` knowledge for shares; `internal/boot/engine.go:750-772` already wires `companion.Authority` into `knowledge.Consumer`.
- **Dispatch fencing:** `internal/persona/runner.go:68-82, 138, 370-570, 825-930` keeps `pending` in-memory (`// shortcut:` at `:68`) and mints random spend `MsgID`s (`:825-829`). `internal/modelwire/wire.go:12-23` and `client.go:209-224` send no request-idempotency header. `internal/persona/store.go:125-131` establishes world-scoped KV (`PERSONAS_<world_ns>`).
- **Starter readiness:** `Taskfile.yml:24-33, 257-279`, `README.md:38-103`, `docs/runbooks/creator-surface.md:24-50, 250-271`, and `docs/smoke-results/2026-08-03-bellweather-flash-lite-surface.md` define the token-free preflight/CI and separate operator-authorized paid smoke.

## Goals / Non-Goals

**Goals:** Prove all 4 protected predicates across `SemMachina` projection seams and cleanly split the missing `SemEngine` substrate ask; wire revision-fenced companion hint resets on newly committed companion knowledge; durably fence persona dispatch (`TaskID → LoopID → initial RequestID`) and spend emission across crashes; execute and record the workstation Bellweather starter readiness rehearsal.
**Non-Goals:** Hand-roll a local `graph-ingest` substitute (M6); alter hint ladder levels, companion voice, or initiative caps; run paid Gemini smoke without explicit owner authorization.

## Decisions

### D1 — Canonical truth protection on `SemEngine v0.1.0-alpha.16`
- **Option A (Recommended):** Keep `SemMachina`'s domain + `projectioncontract` defenses, add real-ingest integration tests proving all 4 immutable predicates are rejected on every contract seam, keep `mystery-case/spec.md` honest about current enforcement, and file one upstream `SemEngine` issue for `vocabulary` + `graph-ingest` write-seam immutability. *Cost:* small (tests + upstream issue). *Blast radius:* `internal/graphio`, `internal/projectioncontract`, specs. *Forecloses:* claiming raw `graph-ingest`/operator-write rejection on `v0.1.0-alpha.16`.
- **Option B:** Keep `mystery-companion-hardening` and #12 blocked until an unreleased `SemEngine` tag ships protected-predicate enforcement. *Cost:* zero code now, stalls milestone close. *Blast radius:* blocks #12. *Forecloses:* shipping unblocked D2/D3 hardening and starter readiness now.
- **Option C (Rejected by M6):** Add a `SemMachina`-local NATS/ingest proxy intercepting writes. *Cost:* medium. *Blast radius:* `internal/boot`, `internal/graphio`. *Forecloses:* M6 compliance and still misses direct `ENTITY` writers.
- **Adopter seam:** New graph writers must declare a `projectioncontract.Contract` omitting `vocabulary.ImmutablePredicates()`. If a developer bypasses `projectioncontract` via raw `graph.mutation.*` or `ENTITY`, `SemEngine v0.1.0-alpha.16` will not reject writes to resident protected predicates until the upstream ask lands.

### D2 — Revision-fenced knowledge-driven companion hint reset
- **Option A (Recommended):** Add `companion.bond.hint-reset-revision` (monotonic uint64 watermark of the latest applied runtime companion knowledge `KVRevision`) to `projectioncontract.CompanionBondHint`. Have `companion.Authority` read bonds via `GetEntityExact`, fence both `AdvanceHint` and `ResetHintForKnowledge` with `ReconcileAt` (rereading on `MutationRevisionConflict`), and call `ResetHintForKnowledge` synchronously from `knowledge.Granter` (before writing `turn.knowledge.ref`) only when the recipient is a bonded companion, did not already hold an imported-seed knowledge entity for that evidence, and `grantRev > bond.HintResetRevision`. *Cost:* low-medium. *Blast radius:* `vocabulary`, `projectioncontract`, `companion`, `knowledge`, `boot`. *Forecloses:* automatic resets from hypothetical out-of-band knowledge writers that bypass `knowledge.Granter`.
- **Option B:** Add an async `ENTITY_STATES` KV-watch consumer watching `*.epistemic.knowledge.*` births. *Cost:* higher (new consumer lifecycle, bootstrap/import filtering). *Blast radius:* `internal/boot`, `internal/companion`. *Forecloses:* synchronous turn-boundary visibility (races against the same turn's companion stage or next hint turn).
- **Adopter seam:** Any runtime companion knowledge writer must call `Authority.ResetHintForKnowledge(ctx, recipientID, grantRev)` with the grant's exact `KVRevision`. Skipping it leaves the hint ladder unreset; duplicate, stale, or concurrent calls are safely suppressed or retried by the watermark and revision CAS.

### D3 — Crash-safe persona dispatch fencing (`SemMachina` persona layer)
- **Option A (Recommended):** Persist a world-scoped NATS KV dispatch journal (`PERSONA_DISPATCH_<world_ns>`, file storage, `History: 1`, matching `PERSONAS_<world_ns>`) keyed by `TaskID` recording `{LoopID, InitialRequestID, TaskDigest, State: claimed|responded|completed, Iteration, Messages, Response/CallErr, Spends}` via atomic `Create` + revision-CAS `Update`. Derive deterministic `InitialRequestID` (`sha256("persona-request/v1", taskID, loopID, 1)`) and deterministic spend `MsgID` (`spend/<loopID>/iter-<N>/attempt-<A>`), send `Idempotency-Key`/`X-Request-Id` on `modelwire.ChatCompletionRequest`, reuse persisted responses/spends across crashes, and remove the `// shortcut:` at `internal/persona/runner.go:68`. *Cost:* medium. *Blast radius:* `internal/persona`, `internal/modelwire`, `internal/boot`. *Forecloses:* in-memory-only runner shortcuts; note that provider-side dedup of an already-sent in-flight HTTP request remains provider-dependent.
- **Option B:** Persist dispatch state in `ObjectStore` blobs. *Cost:* medium. *Blast radius:* `internal/content`, `internal/persona`. *Forecloses:* atomic KV `Create`/CAS claim fencing and mixes operational loop state with content artifacts.
- **Adopter seam:** `persona.NewRunner` requires a durable dispatch store (`WorldNamespace` / KV) at boot (`internal/boot/engine.go:706-714`); omitting it fails closed at construction rather than silently reverting to in-memory tracking.

### D4 — Workstation Bellweather starter readiness rehearsal
- **Option A (Recommended):** Run and record the complete token-free workstation rehearsal (`task play -- --check`, `task smoke:surface:preflight`, and `task default` including `smoke:surface:isolation` and all 5 Docker Go lanes) in `docs/smoke-results/<date>-bellweather-semengine-starter-readiness.md`, linked from `README.md` and `docs/runbooks/creator-surface.md`; keep paid Gemini smoke separate under `SEMMACHINA_PAID_SMOKE=1`. *Cost:* low, zero API spend. *Blast radius:* docs only. *Forecloses:* live-provider proof inside #12.
- **Option B:** Also require an operator-authorized paid Gemini browser run (`SEMMACHINA_PAID_SMOKE=1 task smoke:gemini:surface`) inside #12. *Cost:* live API spend + owner key/approval gate. *Blast radius:* docs + operator workflow. *Forecloses:* token-free milestone completion.
- **Adopter seam:** Operators run `task play -- --check` and `task smoke:surface:preflight` before supplying credentials; skipping them defers prerequisite errors until a paid session starts.

## Risks / Trade-offs

- Raw NATS/`ENTITY` writes bypassing `projectioncontract` remain unguarded until the upstream `SemEngine` ask (D1) ships; tracked explicitly so nothing is misstated in specs.
- In-flight HTTP crash recovery (between `claimed` and `responded`) reuses `InitialRequestID` on `Idempotency-Key`/`X-Request-Id`; non-deduping external providers may still bill a second call if a crash occurs mid-flight before any response bytes arrive.
- `PERSONA_DISPATCH_<world_ns>` records grow one key per persona task; retention stays aligned with `AGENT` stream bounds in a follow-up if campaigns grow very large (one-world MVP is small).

## Migration Plan

1. Obtain owner approval on `proposal.md` + `design.md` (single digest covers D1–D4).
2. Execute Tasks 1–3 TDD-first (`RED` tests on unmodified code, then minimal implementation + `ateam mutate` checks).
3. Execute Task 4 workstation rehearsal and doc updates, run `task verify` + `task default`, obtain independent cross-provider review, then archive `mystery-companion-hardening`.

## Open Questions

- **OQ1 (Owner ruling — D1):** Confirm splitting `SemEngine` write-seam protected-predicate enforcement into an upstream `SemEngine` issue so #12 resolves cleanly on `v0.1.0-alpha.16`. **Recommended:** D1 Option A.
- **OQ2 (Owner ruling — D4):** Confirm the token-free workstation rehearsal suffices for #12's readiness evidence, keeping paid Gemini smoke separate. **Recommended:** D4 Option A.

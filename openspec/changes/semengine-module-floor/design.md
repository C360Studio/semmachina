# Design: SemEngine Module Floor, Vocabulary, Transport, and Payload Registration

## Context

Verified in this session against `semengine@v0.1.0-alpha.11` in `GOMODCACHE` and this worktree:

- `go.mod:3-6` pins `go 1.26.4` and `semstreams v1.0.0-beta.160`; `semengine@v0.1.0-alpha.11/go.mod:3`
  requires `go 1.26.11` and `nats-server/v2 v2.15.3`.
- `internal/world/compat.go:12,22` hardcodes `EngineModulePath = "github.com/c360studio/semstreams"`
  and `EngineVersion = "v1.0.0-beta.160"`; `fixtures/worlds/{starter,bellweather-maze}/manifest.yaml`
  declare `>=v1.0.0-beta.150 <v2.0.0` and `>=v1.0.0-beta.160 <v2.0.0`.
- `internal/vocabulary/world.go:355,434-441,458-474` hardcodes `PlatformSegment = "semmachina"` and
  composes `org.platform.domain.system.type.instance` (`<org>.semmachina.<world_ns>.<template>.<type>.<id>`).
  `semengine/pkg/types/entity_id.go:72-104` defines ADR-102 `org.platform.system.domain.type.instance`.
- `internal/vocabulary/registration.go:104-133` calls `semstreams/vocabulary.RegisterPredicate` in a
  loop; `semengine/vocabulary/pack.go:110-116,237` provides `PackSpec` and atomic `RegisterPack`
  with monotonic `RuleOpaque` latching (`pack.go:344-346`).
- `internal/vocabulary/closure_test.go:34-187` scans Go AST constants against package slices only.
- `internal/projectioncontract/contracts.go:71-111` declares 12 hand-written contracts using
  `*.semmachina.*.*.<type>.*`; multi-contract engine entities (`turn`, `campaign`) keep separate
  contracts because `semengine/pkg/projection/contract.go:134-137` forbids `BirthPredicates` ∩ `Groups`.
- `internal/graphio/store.go:175-190,510-571` calls `semstreams/pkg/projection` without
  `ExpectedRevision` (`semengine/pkg/projection/mutation_types.go:53,121` adds `ExpectedRevision` and
  `MutationRevisionConflict`); `birthMatches` checks `EntityIndexingProfile` (`semengine/processor/graph-ingest/ingest.go:301`).
- `payloadbuiltins.Register` is called in 9 files (`cmd/{semmachina,bellweather-smoke,bellweather-surface-stack}`,
  `internal/{boot,payload,stage,testinfra,e2e}`); `semengine` replaces it with
  `message.RegisterPayloads` (`message/generic_json.go:33`) and `objectstore.RegisterPayloads`
  (`storage/objectstore/stored_message.go:17`).
- Non-leaf packages (`internal/{boot,persona,stage,testinfra,e2e}`, `cmd/*`) still wire `semstreams`
  processors (`graph-ingest`, `rule`, `agentic-*`, `service`, `gateway/graph-gateway`) scoped to #6–#8.

## Goals / Non-Goals

- **Goals:** Adopt `semengine@v0.1.0-alpha.11` and Go `1.26.11`; migrate `internal/{vocabulary,payload,dice,graphio,projectioncontract,content}` and `world/compat.go`; switch to ADR-102 IDs + `campaign.template.id`; register core vocabulary via `PackSpec`/`RegisterPack` with bijection test; wire `ExpectedRevision` + `MutationRevisionConflict`; replace `payloadbuiltins.Register`; keep `task verify` green.
- **Non-Goals:** Replacing `semstreams` agentic (#6), rule/lifecycle/boot (#7), or surface/GraphQL (#8) processors; removing `semstreams` from `go.mod` (#8); external `semvocab/shacl` packs (#15).

## Decisions

### D1. Dual-substrate coexistence bridge across #5 → #8
- **Option A (Recommended):** Keep `semstreams` in `go.mod` until #8. Migrate the 6 leaf packages and
  pure-data callers to `semengine` types. Add minimal `// shortcut:` adapter shims only at the
  `semstreams` processor boundaries (`boot`, `testinfra`, `cmd/*`, and a temporary `semstreams/vocabulary`
  mirror inside `RegisterPredicates()` until `processor/rule` moves in #7).
  - *Cost:* Mechanical import updates + ~3 narrow shims deleted in #7–#8.
  - *Blast radius:* Whole repo compiles and passes `task verify` + Docker tests continuously.
  - *Forecloses:* Nothing; #6–#8 delete each shim in turn.
- **Option B:** Leave `semstreams` types on leaf signatures and only wrap `semengine` internally.
  - *Cost:* Low today, but duplicates migration work and fails #5's DoD. *Forecloses:* Real `semengine` leaf adoption in #5.
- **Option C:** Fold #6–#8 into #5 and delete `semstreams` immediately.
  - *Cost:* Massive unreviewable PR mixing persona runner, rules, and GraphQL. *Forecloses:* Independent milestone gates.
- **Adopter seam:** New code in #6–#8 must import `semengine/{message,graph,pkg/types,pkg/errs,pkg/projection,payloadregistry,vocabulary,storage,natsclient}` and delete `// shortcut:` bridges when their `semstreams` processor migrates; ignoring this causes compile-time type mismatches.

### D2. ADR-102 6-part Entity-ID layout and `PlatformSegment` retirement
- **Option A (Recommended):** Update `ComposeEntityID(org, platform, worldNS, domain, typeSegment, instance)`
  and `SiblingTypePrefix` to `org.platform.system.domain.type.instance` (`pos 1-2` = `platform.org`/`platform.id`,
  `pos 3` = `<world_ns>`, `pos 4-5` = `<domain>.<type>` matching `EntityTypeSpec.DomainType`: `world.*`,
  `mystery.*`, `epistemic.*`, `companion.*`, `engine.{campaign,turn}`). Add `campaign.template.id` to
  `CampaignBirthContract`. Update `projectioncontract` and `rulepack` patterns to `*.*.*.<domain>.<type>.*`.
  - *Cost:* Touches `vocabulary/world.go`, `projectioncontract`, `rulepack`, `world`, `campaign`, and test ID literals.
  - *Blast radius:* Clean break aligned with `semvocab/shacl` (`*.*.*.<domain>.<type>.*`) for #15.
  - *Forecloses:* Reading pre-cutover `*.semmachina.*` KV databases without re-import.
- **Option B:** Keep hardcoded `PlatformSegment = "semmachina"` and single `world` domain.
  - *Cost:* Fewer test edits, but violates ADR-102 (`entity_id.go:84`) and misaligns `EntityTypeSpec.DomainType`. *Forecloses:* Clean domain delegation in #15.
- **Adopter seam:** Callers supply configured `platform` (never `"semmachina"`) and derive `<domain>.<type>` via `vocabulary.DomainTypeForKind`; omitting this fails `ValidateEntityID` or pattern matching.

### D3. Core vocabulary via Go-built `PackSpec` and bijection test
- **Option A (Recommended):** Build `vocabulary.CorePack() ssvocab.PackSpec` from typed Go constants
  (predicates with `RuleOpaque`/`DataType` + `EntityTypes` with `DomainType`), register via
  `ssvocab.RegisterPack(CorePack())`, and check Go-constant ↔ `CorePack` bijection in `closure_test.go`.
  - *Cost:* Minimal code; preserves compile-time safety. *Blast radius:* `internal/vocabulary` only. *Forecloses:* Nothing (#15 layers external SHACL/YAML packs on top).
- **Option B:** Embed a hand-maintained YAML file (`//go:embed core-pack.yaml`).
  - *Cost:* Extra parser/drift surface before #15 needs YAML packs. *Forecloses:* Zero-drift Go-constant single source.
- **Adopter seam:** Every new core predicate or `EntityKind` must appear in `CorePack()`, enforced by `closure_test.go`; doing nothing fails `task test:unit`.

### D4. Additive `ExpectedRevision` fencing on `graphio.Store`
- **Option A (Recommended):** Add `GetEntityExact(ctx, id) (*graph.EntityState, uint64, error)`,
  `ReconcileAt(ctx, target, entityID, expectedRevision, desired)`, and `ErrRevisionConflict` wrapping
  `projection.MutationRevisionConflict`. Keep `Reconcile(...)` delegating with `ExpectedRevision: 0`
  (client-read fencing per `semengine/pkg/projection/mutation_client.go:161`). Verify `birthMatches`
  against `semengine` `graph-ingest`'s `EntityIndexingProfile` triple.
  - *Cost:* Small additive API; zero forced churn on single-writer turn stages. *Blast radius:* `internal/graphio` + callers opting into explicit revision fencing. *Forecloses:* Nothing.
- **Option B:** Require `expectedRevision uint64` on `Store.Reconcile` immediately across all callers.
  - *Cost:* Broad signature churn across ~15 callers that do not hold a read revision. *Forecloses:* Incremental adoption.
- **Adopter seam:** Read-modify-write callers use `GetEntityExact` + `ReconcileAt` and handle `errors.Is(err, graphio.ErrRevisionConflict)`; callers using `Reconcile` retain client-read fencing.

## Risks / Trade-offs

- **Go `1.26.11` toolchain:** Local host currently runs `go1.26.4`; `go 1.26.11` in `go.mod` requires
  `GOTOOLCHAIN=auto` (or installing `go1.26.11` in local/CI toolchains) before building.
- **Temporary dual-substrate shims:** Must be tagged `// shortcut:` and removed in #7–#8 so no
  `semstreams` dependency lingers past #8.

## Migration Plan

1. Pin `semengine@v0.1.0-alpha.11` + `go 1.26.11`; update `world/compat.go` and fixture manifests.
2. Migrate `internal/vocabulary` (ADR-102 IDs, `CorePack`/`RegisterPack`, bijection test) and `internal/projectioncontract`.
3. Migrate `internal/{payload,dice,graphio,content}` (`ExpectedRevision`, `birthMatches`, explicit payload registration) and non-processor callers + minimal `#6–#8` boundary shims.
4. Run `task verify` and relevant Docker integration tests; archive change after review approval.

## Open Questions

- None blocking beyond D1–D4 (each has a marked recommendation accepted by approving `proposal.md`).
  Note for owner/CI: `go 1.26.11` is required by `semengine@v0.1.0-alpha.11/go.mod:3` while this host
  currently has `go1.26.4`; confirm `GOTOOLCHAIN=auto` or local `go1.26.11` installation is acceptable.

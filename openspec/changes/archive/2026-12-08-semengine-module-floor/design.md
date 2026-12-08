# Design: SemEngine Module Floor, Vocabulary, Transport, and Payload Registration

## Context

Verified in this session against `semengine@v0.1.0-alpha.11` in `GOMODCACHE` and this worktree:

- `go.mod:3-6` pins `go 1.26.4` and `semstreams v1.0.0-beta.160`; `semengine@v0.1.0-alpha.11/go.mod:3`
  requires `go 1.26.11` and `nats-server/v2 v2.15.3`.
- `internal/world/compat.go:12,22` pins `EngineModulePath` / `EngineVersion` to `semstreams`;
  `fixtures/worlds/{starter,bellweather-maze}/manifest.yaml` declare `beta.150`/`beta.160` ranges.
- `internal/vocabulary/world.go:355,434-474` hardcodes `PlatformSegment = "semmachina"` and legacy
  `org.platform.domain.system.type.instance`; `semengine/pkg/types/entity_id.go:72-104` defines
  ADR-102 `org.platform.system.domain.type.instance`.
- `fixtures/worlds/starter/rules/{00-spent-supplies,10-wounded-earns-mercy,20-wounded-drops-gear}.json:7`
  hardcode `*.semmachina.*.*.<type>.*` patterns alongside `internal/rulepack/{pack,caseflow}.go`.
- `internal/vocabulary/registration.go:104-133` loops `semstreams/vocabulary.RegisterPredicate`;
  `semengine/vocabulary/pack.go:110-116,237,344-346` provides `PackSpec`, atomic `RegisterPack`, and
  monotonic `RuleOpaque` latching. `internal/vocabulary/closure_test.go:34-187` checks AST only.
- `internal/projectioncontract/contracts.go:71-111` declares 12 contracts (`*.semmachina.*`);
  multi-contract `turn`/`campaign` stay hand-declared (`semengine/pkg/projection/contract.go:134-137`).
- `internal/graphio/store.go:175-190,510-571` omits `ExpectedRevision` (`semengine/pkg/projection/mutation_types.go:53,121`
  adds `ExpectedRevision` + `MutationRevisionConflict`); `birthMatches` checks `EntityIndexingProfile`
  (`semengine/processor/graph-ingest/ingest.go:301`).
- `payloadbuiltins.Register` appears in 9 files (`cmd/*`, `internal/{boot,payload,stage,testinfra,e2e}`);
  `semengine` replaces it with `message.RegisterPayloads` (`message/generic_json.go:33`) and
  `objectstore.RegisterPayloads` (`storage/objectstore/stored_message.go:17`).
- Non-leaf `semstreams` consumers remain until #6–#8: `processor/agentic-*` (#6), `processor/rule`
  and `processor/graph-{ingest,index}` / `service` (#7), and `gateway/graph-gateway` / `graph-query` (#8).

## Goals / Non-Goals

- **Goals:** Adopt `semengine@v0.1.0-alpha.11` + Go `1.26.11`; migrate `internal/{vocabulary,payload,dice,graphio,projectioncontract,content}` and `world/compat.go`; adopt ADR-102 IDs + starter rule patterns + `campaign.template.id`; register `CorePack()` via `RegisterPack` at the composition root with bijection test; wire `ExpectedRevision` + real-ingest protected-predicate write check; replace `payloadbuiltins.Register`.
- **Non-Goals:** Replacing `semstreams` agentic (#6), rule/lifecycle/boot (#7), or surface/GraphQL (#8) processors; removing `semstreams` from `go.mod` (#8); external `semvocab/shacl` packs (#15); migrating existing persisted campaign databases.

## Decisions

### D1. Dual-substrate coexistence bridge across #5 → #8
- **Option A (Recommended):** Retain `semstreams` in `go.mod` until #8. Migrate the 6 leaf packages
  and pure-data callers to `semengine`. Scope every `// shortcut:` bridge to a live legacy processor
  or registry consumer (`semstreams/vocabulary` mirror for `semstreams/processor/rule` until #7;
  `semstreams/{natsclient,payloadregistry,component}` adapters for `boot`/`testinfra`/`cmd/*` until
  #6–#8), deriving any legacy registrations from the same core definitions (`CorePack()`, payload list).
  - *Cost:* Mechanical import updates + targeted consumer bridges deleted in #6–#8.
  - *Blast radius:* Entire repo builds and passes `task verify` + Docker tests continuously.
  - *Forecloses:* Nothing; each bridge disappears when its live consumer migrates.
- **Option B:** Keep `semstreams` types on leaf signatures and wrap `semengine` internally.
  - *Cost:* Duplicates work and misses #5's DoD. *Forecloses:* Real `semengine` leaf adoption in #5.
- **Option C:** Fold #6–#8 into #5 and delete `semstreams` now.
  - *Cost:* Unreviewable big-bang PR. *Forecloses:* Independent milestone gates.
- **Adopter seam:** #6–#8 code must import `semengine` data/transport packages and remove each bridge as its legacy consumer migrates; ignoring this causes compile-time type mismatches.

### D2. ADR-102 6-part Entity-ID layout, starter rules, and persisted campaigns
- **Option A (Recommended):** Use ADR-102 (`org.platform.system.domain.type.instance`) for new
  instances: `ComposeEntityID(org, platform, worldNS, domain, typeSegment, instance)` and
  `SiblingTypePrefix` use configured `platform` (never `"semmachina"`), `<domain>.<type>` matching
  `EntityTypeSpec.DomainType` (`world.*`, `mystery.*`, `epistemic.*`, `companion.*`, `engine.{campaign,turn}`),
  and `campaign.template.id` in `CampaignBirthContract`. Update `projectioncontract`, `rulepack`, and
  `fixtures/worlds/starter/rules/*.json` patterns to `*.*.*.<domain>.<type>.*`, and test a selected
  starter rule against a configured platform other than `semmachina`. Before cutover of an existing
  instance, establish how its campaign facts and references survive, or obtain an explicit owner
  decision accepting a fresh start.
  - *Cost:* Touches `vocabulary/world.go`, `projectioncontract`, `rulepack`, starter rules, `world`, `campaign`, and tests.
  - *Blast radius:* Clean ADR-102 alignment for new instances and `semvocab/shacl` (#15).
  - *Forecloses:* Nothing for existing instances (migration vs fresh-start decision remains explicit).
- **Option B:** Keep `PlatformSegment = "semmachina"` and collapse all kinds into one `world` domain.
  - *Cost:* Fewer test edits, but violates ADR-102 (`entity_id.go:84`). *Forecloses:* Domain delegation in #15.
- **Adopter seam:** Callers supply configured `platform` and derive `<domain>.<type>` via `vocabulary.DomainTypeForKind`; omitting this fails `ValidateEntityID` or rule/contract pattern matching.

### D3. Core vocabulary via Go-built `PackSpec` registered at the composition root
- **Option A (Recommended):** Build `vocabulary.CorePack() ssvocab.PackSpec` from typed Go constants
  (predicates with `RuleOpaque`/`DataType` + `EntityTypes` with `DomainType`), register it via
  `ssvocab.RegisterPack(CorePack())` at the composition root per ADR-001 (with legacy mirror derived
  from `CorePack()` until #7), keep `turn`/`campaign` hand-declared in `projectioncontract`, and check
  Go-constant ↔ `CorePack` bijection in `closure_test.go`.
  - *Cost:* Minimal code; single Go source of truth. *Blast radius:* `internal/vocabulary` + boot entrypoints. *Forecloses:* Nothing (#15 layers external packs on top).
- **Option B:** Embed a hand-maintained YAML pack (`//go:embed`).
  - *Cost:* Extra drift surface before #15 needs YAML packs. *Forecloses:* Zero-drift Go constants.
- **Adopter seam:** Every new core predicate or `EntityKind` must appear in `CorePack()`, enforced by `closure_test.go`; binaries/tests must register the pack at bootstrap.

### D4. Revision-fenced `graphio` writes and protected-predicate verification
- **Option A (Recommended):** Add `GetEntityExact(ctx, id) (*graph.EntityState, uint64, error)` and
  `ReconcileAt(ctx, target, entityID, expectedRevision, desired)` on `graphio.Store`; keep `Reconcile`
  passing `ExpectedRevision: 0` (client-read fencing per `mutation_client.go:161`). Preserve the
  wrapped SemEngine `MutationError` and inspect its `MutationRevisionConflict` kind (no custom conflict
  sentinel). Verify `birthMatches` against `semengine` `graph-ingest`'s `EntityIndexingProfile` triple
  and add a real-ingest test proving unauthorized writes to protected predicates are refused and the
  protected fact survives.
  - *Cost:* Minimal additive API; zero forced churn on single-writer turn stages. *Blast radius:* `internal/graphio` + callers opting into explicit revision fencing. *Forecloses:* Nothing.
- **Option B:** Require `expectedRevision` on `Store.Reconcile` across all callers now.
  - *Cost:* Broad signature churn across ~15 callers. *Forecloses:* Incremental adoption.
- **Adopter seam:** Read-modify-write callers use `GetEntityExact` + `ReconcileAt` and check `errors.As(err, &mErr)` with `mErr.Kind == projection.MutationRevisionConflict`.

## Risks / Trade-offs

- **Go `1.26.11` toolchain:** Local host runs `go1.26.4`; `go 1.26.11` requires `GOTOOLCHAIN=auto` or
  installing `go1.26.11` locally/in CI.
- **Persisted instances:** Existing pre-ADR-102 campaign stores are not migrated by #5 and require an
  explicit migration plan or owner fresh-start decision before cutover.

## Migration Plan

1. Pin `semengine@v0.1.0-alpha.11` + `go 1.26.11`; update `world/compat.go` and fixture manifests.
2. Migrate `internal/vocabulary` (`CorePack`/`RegisterPack` at composition root, ADR-102 IDs, bijection test), `internal/projectioncontract`, and starter/engine rule patterns.
3. Migrate `internal/{payload,dice,graphio,content}` (`ExpectedRevision`, `birthMatches`, real-ingest protected-predicate check, explicit payload registration) and callers with consumer-scoped `#6–#8` bridges.
4. Run `task verify` + Docker integration tests; archive change after approving review record.

## Open Questions

- None blocking beyond D1–D4 (each recommended option is accepted by approving `proposal.md`). Confirm
  `GOTOOLCHAIN=auto` or local `go1.26.11` availability for CI/local builds.

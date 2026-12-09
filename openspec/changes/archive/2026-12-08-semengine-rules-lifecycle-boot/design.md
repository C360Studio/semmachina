# Design: Migrate Rule Packs, Lifecycle Workflows, and Boot Composition to SemEngine

## Context

Verified in this session against `semengine@v0.1.0-alpha.14` in `GOMODCACHE` and this worktree:

- `internal/boot/components.go:12-23,49-118,126-139,305-366,368-421` composes `semstreams` `graph-ingest`, `graph-index`, `objectstore`, `rule`, `lifecycle.NewManager`, `service.ComponentManager`, and `legacyManagedLookup`. `internal/boot/engine.go:114-125,178-183,537-572,607-620` keeps dual `client`/`seClient`, `legacyPayloads`, `graphio.WithLegacyIngestCompatibility()`, and registers `caseflow.Workflow()` in `StepLifecycle` after `StepWorld`.
- `internal/boot/checks.go:115-182` polls `readiness.BucketGraphStatus` / `readiness.KeyRule`; in `semengine/graph/readiness/watcher.go:45-75`, the bucket is `graph.BucketGraphStatus` and the rule key is `readiness.RuleKey(packID)` (`"rule." + packID`).
- `internal/boot/rules.go:111-227` and `internal/world/rulescope.go:216-293` walk `OnEnter`/`OnExit`/`WhileTrue`/`OnRecovery`/`Actions` only (missing `OnDeadline`), allow `ActionTypeDeny` and `RelatedPatterns` (both absent in `semengine/processor/rule`), and mutate `rule.Action` struct fields directly.
- `internal/rulepack/{pack,config,caseflow}.go` use `semstreams/processor/rule` (`EntityWatchBuckets`, `rule.NewConfig`, `rule.ValidateDefinition`, `Action.Subject`/`Properties`); `pack.go:404-415` checks `turn.roll.band` against `vocabulary.RollBands()` rather than `MechanicSpec.RollBands()` (`internal/vocabulary/resolution.go:17-67`).
- `internal/graphio/legacy_ingest.go:1-292`, `internal/graphio/store.go:156-163,299,380,572,621`, `internal/payload/registry.go:124-219`, and `internal/vocabulary/registration.go:9,141-148` hold `#5` compatibility shims; `cmd/bellweather-surface-stack/main.go:137-141,269-306` passes `legacyPayloads` to `startReadSurface`, though `graph-query` and `graph-gateway` do not consume it and beta.160's `ComponentManager` accepts a nil `PayloadRegistry`.
- `internal/testinfra/harness.go:27-34,76-96,193-268,295-373` boots `semstreams` `graph-ingest`/`graph-index` on NATS `2.14.4`, while `internal/graphio/store_integration_test.go:67` already runs `nats:2.15.3-alpine`.
- In `semengine@v0.1.0-alpha.14`: `processor/rule/action.go:60-127` stores action fields in `Body json.RawMessage` (refusing field/Body drift); `processor/rule/config.go:22-65,160-225` removes `entity_watch_buckets` and requires one `kv-watch` `ENTITY_STATES` input (`Keys: nil, History: false`) plus declared JetStream outputs for acknowledged stream publication; `processor/rule/register.go:20-67` injects `LifecycleManager` via `rule.RegisterWith` (checking workflows at processor build time); `processor/graph-{ingest,index}/config.go:35-40` refuse `ports.outputs`; `composition/validate.go:21` validates catalog + config offline.

## Goals / Non-Goals

- **Goals:** Pin `semengine v0.1.0-alpha.14`; migrate `internal/{rulepack,caseflow,world,boot,testinfra}` and tests to `SemEngine`; delete all `#5` legacy bridges and verify malformed source-less record rejection; enforce `on_deadline`/`cron` preflight and `MechanicSpec.RollBands()` sync; pass `task verify`, `task test:integration`, `task test:pipeline`, and `task test:recovery` with zero skips.
- **Non-Goals:** Migrating `cmd/bellweather-surface-stack` (`graph-query`/`graph-gateway`) or removing `semstreams` from `go.mod` (`#8`); external `semvocab/shacl` packs (`#15`); migrating persisted legacy `semstreams` state.

## Decisions

### D1. SemEngine module pin: `v0.1.0-alpha.14` vs. `v0.1.0-alpha.15`
- **Option A (Recommended):** Pin `github.com/c360studio/semengine` in `go.mod` and `internal/world/compat.go` `EngineVersion` to `v0.1.0-alpha.14` per the owner's explicit ruling (`#issuecomment-7532281648`), adopting `alpha.12` `RuleKeyed`, `alpha.13` `DeclarePorts` / `ports.outputs`-free `graph-ingest` & `graph-index`, and `alpha.14` `QueryPosition` / `spatial_enabled` & `temporal_enabled`. Fixtures (`>=v0.1.0-alpha.11 <v1.0.0`) already admit `alpha.14`.
  - *Cost:* Zero scope drift from `#issuecomment-7532281648`. *Blast radius:* `go.mod`, `go.sum`, `internal/world/compat.go`. *Forecloses:* Deferring `#905` stream-lane `updated_at` and `#903` staleness gauge until `#8` or a later bump.
- **Option B:** Jump to `v0.1.0-alpha.15` immediately for `#905`/`#903`.
  - *Cost:* Overrides an explicit owner pin ruling without being a prerequisite for `#7`. *Forecloses:* Following `#issuecomment-7532281648` verbatim.
- **Adopter seam:** `go.mod` and `world.EngineVersion` stay locked by `internal/world/compat_test.go`; fixtures already accept `v0.1.0-alpha.14`.

### D2. Native SemEngine composition (`RegisterWith`, `composition.Validate`, `Action.Body`, `RuleKey`, NATS `2.15.3`)
- **Option A (Recommended):** Migrate `internal/{rulepack,caseflow,world,boot,testinfra}` to one native `SemEngine` client and payload registry: register `e.lifecycle` via `rule.RegisterWith`, register `caseflow.Workflow()` before rule processor construction, and attach the imported case after world load (`StepLifecycle`). Replace `entity_watch_buckets` with one `ENTITY_STATES` `kv-watch` input (`Keys: nil, History: false`), retain all existing JetStream stage output ports beside `graph_mutations` (SemEngine's publisher selects acknowledged JetStream publication by declared output subject and otherwise falls back to core NATS), and bind the first three positions of each six-position pattern to the selected instance while retaining the rule's narrowed suffix (e.g., `<org>.<platform>.<world_ns>.engine.turn.*`, reusing `internal/boot/experience.go`'s narrowing) since the single watch sees the whole bucket. Decode/rewrite `rule.Action.Body` JSON and validate with `rule.DecodeDefinition` + `rule.Load`. Use `graph-ingest`/`graph-index` `DefaultConfig()` without `ports.outputs`. Validate the combined `{graph-ingest, graph-index, objectstore, rule-processor}` manifest once with `composition.Validate`, retaining exact cross-barrier provider checks (`validateUnionManifest`). Because `SemEngine v0.1.0-alpha.14` `ComponentManager.analyzeBootComposition()` validates `graph_mutations` providers within a single manager and refuses `rule-processor` without `graph-ingest` while `StepGraph` must activate before `StepWorld` and `StepRules`, run `StepGraph` and `StepAgentic` under `service.ComponentManager` and manage the single admitted `rule-processor` barrier directly (`ruleRegistry.CreateComponent` + `Initialize`/`Start`/`Stop` in reverse activation order), checking barrier-started state alongside the fresh `GRAPH_STATUS/rule.<pack_id>` ready/bootstrap-complete record. Preserve logical `objectstore` binding for both trajectory and content, use resolved `Config.Platform` consistently for graph and rule authorities, and run `testinfra` / integration harnesses on `nats:2.15.3-alpine`.
  - *Cost:* Clean single-substrate boot and testinfra; removes dual NATS clients and duplicate registries.
  - *Blast radius:* `internal/{rulepack,caseflow,world,boot,testinfra,e2e,stage}` + integration tests.
  - *Forecloses:* Legacy `semstreams` rule/graph/lifecycle processors in `boot` and `testinfra`.
- **Option B:** Keep dual `semstreams`/`semengine` clients and skip `composition.Validate` until `#8`.
  - *Cost:* Fails `#7` DoD and leaves dead bridge state. *Forecloses:* Offline port/ownership validation in `#7`.
- **Adopter seam:** Composition roots register lifecycle workflows before rule processor construction, omit `ports.outputs` on `graph-{ingest,index}`, declare JetStream output ports for every acknowledged rule publish subject, scope effective rule patterns to the instance prefix, and decode `rule.Action.Body` rather than mutating copied struct fields.

### D3. Delete all temporary `#5` legacy bridges and drop unused surface registry (100% greenfield)
- **Option A (Recommended):** Delete `internal/graphio/legacy_ingest.go`, `WithLegacyIngestCompatibility()`, `RegisterLegacyPayloads`, `legacyvocab` mirror (`internal/vocabulary/registration.go:9,141-148`), `legacyManagedLookup` (`internal/boot/components.go:368-421`), and `Engine.legacyPayloads`. Remove `WithLegacyIngestCompatibility()` from all callers (`boot`, `cmd/bellweather-{smoke,surface-stack}`, integration tests). In `cmd/bellweather-surface-stack/main.go`, remove the `RegisterLegacyPayloads` call, the `payloads` argument to `startReadSurface`, and its `PayloadRegistry` dependency field, and exercise the existing read-surface startup/readiness path. Add explicit tests verifying both `GetEntityExact` and `GetEntities` reject malformed source-less triples (`lifecycle.unrelated.value`, `world.transition.label`).
  - *Cost:* Pure deletion + targeted negative and read-surface tests. *Blast radius:* `internal/{graphio,payload,vocabulary,boot}` + `cmd/` + integration tests. *Forecloses:* Talking to legacy `semstreams` `graph-ingest` from `graphio.Store`.
- **Option B:** Keep `WithLegacyIngestCompatibility()` or construct a fresh unused legacy payload registry in `cmd/bellweather-surface-stack`.
  - *Cost:* Violates `#issuecomment-7518420098` / `#issuecomment-7532281648` or retains an unused registry with no caller. *Forecloses:* Clean greenfield cutover in `#7`.
- **Adopter seam:** `graphio.NewStore(seClient)` is strictly native SemEngine; malformed source-less triples fail closed on every read path.

### D4. Rule preflight hardening (`OnDeadline`/`cron` + `MechanicSpec.RollBands()`)
- **Option A (Recommended):** Add `MechanicSpec.RollBands() []OutcomeBand` (`internal/vocabulary/resolution.go`) and cross-validate `turn-sequencing.json`'s `turn.roll.band` `in` set against `MechanicSpecFor(Mechanic2d6PbtaV1)` at load (`internal/rulepack/pack.go:404-415`). Walk all action positions including `definition.OnDeadline` in `internal/world/rulescope.go` and `internal/boot/rules.go` (`bindSelectedMechanicsActions`, `selectedMechanicsProjection`, `definitionMutatesGraph`) for projection and bound checks, refuse wall-clock scheduling (`type: "cron"`, `deadline`, `on_deadline`) at every untrusted reactive-pack admission boundary, and rely on `SemEngine`'s strict `rule.DecodeDefinition` / `rule.Load` to refuse retired forms (`deny`, `related_patterns`). Discard the ignored `object` on package `remove_triple` before native action validation, bind `remove_triple` as `reconcile_predicates` with an empty desired set, and preserve `update_triple`'s desired value through the same admission path wherever boot accepts package rules, preserving all existing world-loading and turn-sequencing guarantees.
  - *Cost:* ~80 LOC + unit tests. *Blast radius:* `internal/{vocabulary,rulepack,world,boot}` + tests. *Forecloses:* Untrusted world packs bypassing projection binding or burning idle cost via wall-clock timers.
- **Option B:** Walk `OnDeadline` only in `boot/rules.go` and leave `turn.roll.band` on `vocabulary.RollBands()`.
  - *Cost:* Leaves `world` package loader weaker than boot and misses § 3 guardrail 3. *Forecloses:* Multi-band mechanic sync before `#15`.
- **Adopter seam:** World mechanics JSON files stay `type: "expression"` without `deadline`/`on_deadline`; new mechanics register `RollBands()` on `MechanicSpec`.

## Risks / Trade-offs

- **`cmd/bellweather-surface-stack` bridge:** `cmd/bellweather-surface-stack` still runs `semstreams` `graph-query`/`graph-gateway` against `SemEngine` `graph-ingest`/`graph-index` until `#8`; its startup/readiness path is exercised without an unused payload registry while full GraphQL surface cutover belongs to `#8`.
- **Rule action `Body` mutation:** Discard any ignored `object` on package `remove_triple` before native validation, bind `remove_triple` as `reconcile_predicates` with an empty desired set, and preserve `update_triple`'s desired value when re-encoding `Action.Body` and re-decoding via `rule.DecodeDefinition`.

## Migration Plan

1. Pin `semengine v0.1.0-alpha.14` in `go.mod` (`D1`) and `internal/world/compat.go`.
2. Delete `#5` bridges (`D3`), drop the unused surface registry in `cmd/bellweather-surface-stack`, and migrate `internal/{vocabulary,payload,caseflow,rulepack,world}` (`D2`, `D4`).
3. Migrate `internal/boot`, `internal/testinfra`, `internal/e2e`, `internal/stage`, integration tests, and `cmd/bellweather-*` callers (`D2`, `D3`, `D4`).
4. Run `task verify`, `task mutate:check`, `task test:integration`, `task test:pipeline`, and `task test:recovery`; archive after review approval.

## Open Questions

- None blocking beyond D1–D4 (aligned with owner rulings `#issuecomment-7518420098`, `#issuecomment-7532281648`, and judge rulings `#issuecomment-7534736778`, `#issuecomment-7534844795`).

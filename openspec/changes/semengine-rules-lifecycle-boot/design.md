# Design: Migrate Rule Packs, Lifecycle Workflows, and Boot Composition to SemEngine

## Context

Verified in this session against `semengine@v0.1.0-alpha.14` and `v0.1.0-alpha.15` in `GOMODCACHE` and this worktree:

- `internal/boot/components.go:12-23,49-118,126-139,305-366,368-421` composes `semstreams` `graph-ingest`, `graph-index`, `objectstore`, `rule`, `lifecycle.NewManager`, `service.ComponentManager`, and `legacyManagedLookup`. `internal/boot/engine.go:114-125,178-183,537-572,607-620` keeps dual `client`/`seClient`, `legacyPayloads`, `graphio.WithLegacyIngestCompatibility()`, and registers `caseflow.Workflow()` in `StepLifecycle` after `StepWorld`.
- `internal/boot/checks.go:115-182` polls `readiness.BucketGraphStatus` / `readiness.KeyRule`; in `semengine/graph/readiness/watcher.go:45-75`, the bucket is `graph.BucketGraphStatus` and the rule key is `readiness.RuleKey(packID)` (`"rule." + packID`).
- `internal/boot/rules.go:111-227` and `internal/world/rulescope.go:216-293` walk `OnEnter`/`OnExit`/`WhileTrue`/`OnRecovery`/`Actions` only (missing `OnDeadline`), allow `ActionTypeDeny` and `RelatedPatterns` (both absent in `semengine/processor/rule`), and mutate `rule.Action` struct fields directly.
- `internal/rulepack/{pack,config,caseflow}.go` use `semstreams/processor/rule` (`EntityWatchBuckets`, `rule.NewConfig`, `rule.ValidateDefinition`, `Action.Subject`/`Properties`); `pack.go:404-415` checks `turn.roll.band` against `vocabulary.RollBands()` rather than `MechanicSpec.RollBands()` (`internal/vocabulary/resolution.go:17-67`).
- `internal/graphio/legacy_ingest.go:1-292`, `internal/graphio/store.go:156-163,299,380,572,621`, `internal/payload/registry.go:124-219`, and `internal/vocabulary/registration.go:9,141-148` hold `#5` compatibility shims; `cmd/bellweather-surface-stack/main.go:137-141` still calls `payload.RegisterLegacyPayloads` until `#8`.
- `internal/testinfra/harness.go:27-34,76-96,193-268,295-373` boots `semstreams` `graph-ingest`/`graph-index` on NATS `2.14.4`, while `internal/graphio/store_integration_test.go:67` already runs `nats:2.15.3-alpine`.
- In `semengine@v0.1.0-alpha.14` / `alpha.15`: `processor/rule/action.go:60-127` stores action fields in `Body json.RawMessage` (refusing field/Body drift); `processor/rule/config.go:22-65,160-225` removes `entity_watch_buckets` and requires one `kv-watch` `ENTITY_STATES` input (`Keys: nil, History: false`); `processor/rule/register.go:20-67` injects `LifecycleManager` via `rule.RegisterWith` (checking workflows at build time); `processor/graph-{ingest,index}/config.go:35-40` refuse `ports.outputs`; `composition/validate.go:21` validates catalog + config offline.

## Goals / Non-Goals

- **Goals:** Migrate `internal/{rulepack,caseflow,world,boot,testinfra}` and tests to `SemEngine`; bump `semengine` in `go.mod`; delete all `#5` legacy graph/payload/vocab/boot shims and verify malformed source-less record rejection; enforce `on_deadline`/`cron` preflight and `MechanicSpec.RollBands()` sync; pass `task verify`, `task test:integration`, `task test:pipeline`, and `task test:recovery` with zero skips.
- **Non-Goals:** Migrating `cmd/bellweather-surface-stack` (`graph-query`/`graph-gateway`) or removing `semstreams` from `go.mod` (`#8`); external `semvocab/shacl` packs (`#15`); migrating persisted legacy `semstreams` state.

## Decisions

### D1. SemEngine module pin: `v0.1.0-alpha.15` vs. `v0.1.0-alpha.14`
- **Option A (Recommended):** Bump `github.com/c360studio/semengine` to `v0.1.0-alpha.15` (and `internal/world/compat.go` `EngineVersion` to `"v0.1.0-alpha.15"`, already admitted by fixture `>=v0.1.0-alpha.11 <v1.0.0`). Includes all `alpha.12`–`alpha.14` changes plus `#905` (`graph-ingest` stamps `updated_at` on `ENTITY` stream-lane creates used by `world.Importer`) and `#903` (readiness staleness gauge). Verified zero `HealthStatus.Status` string assignments in SemMachina, so `component.HealthState` adds zero churn.
  - *Cost:* Identical migration diff to `alpha.14`. *Blast radius:* `go.mod`, `go.sum`, `internal/world/compat.go`. *Forecloses:* Nothing.
- **Option B:** Pin `v0.1.0-alpha.14` per `#issuecomment-7532281648`, deferring `#903`/`#905` to `#8`.
  - *Cost:* Stream-imported entities keep zero `updated_at` until mutated. *Forecloses:* Immediate `#905` fix during `#7`.
- **Adopter seam:** `go.mod` and `world.EngineVersion` stay locked by `internal/world/compat_test.go`; fixtures already accept both tags.

### D2. Native SemEngine composition (`RegisterWith`, `composition.Validate`, `Action.Body`, `RuleKey`, NATS `2.15.3`)
- **Option A (Recommended):** Migrate `internal/{rulepack,caseflow,world,boot,testinfra}` fully to `SemEngine`: register `caseflow.Workflow()` on `e.lifecycle` before `rule.RegisterWith(ruleRegistry, rule.Extensions{LifecycleManager: e.lifecycle})` (keeping `StepLifecycle` attach-only after `StepWorld`); replace `entity_watch_buckets` with one `ENTITY_STATES` `kv-watch` input (`Keys: nil, History: false`) and `graph_mutations` output; decode/rewrite `rule.Action.Body` JSON and validate via `rule.DecodeDefinition` + `rule.Load`; use `graph-ingest`/`graph-index` `DefaultConfig()` without `ports.outputs`; run `composition.Validate` offline across the unified catalog + config alongside `validateUnionComponents`; check rule readiness at `graph.BucketGraphStatus` / `readiness.RuleKey(rulepack.PackID)`; run `testinfra` and integration harnesses on `nats:2.15.3-alpine`. Keep `cmd/bellweather-surface-stack/main.go` compiling for `#8` with a local `semstreams/payloadregistry` (`semstreams/message.RegisterPayloads`).
  - *Cost:* Clean single-substrate boot and testinfra; removes dual NATS clients and duplicate registries.
  - *Blast radius:* `internal/{rulepack,caseflow,world,boot,testinfra,e2e,stage}` + integration tests + `cmd/bellweather-surface-stack/main.go`.
  - *Forecloses:* Legacy `semstreams` rule/graph/lifecycle processors in `boot` and `testinfra`.
- **Option B:** Keep dual `semstreams`/`semengine` clients and skip `composition.Validate` until `#8`.
  - *Cost:* Fails `#7` DoD and leaves dead bridge state. *Forecloses:* Offline port/ownership validation in `#7`.
- **Adopter seam:** Composition roots register lifecycle workflows before `rule.RegisterWith`, omit `ports.outputs` on `graph-{ingest,index}`, and decode `rule.Action.Body` rather than mutating copied struct fields.

### D3. Delete all temporary `#5` legacy bridges (100% greenfield)
- **Option A (Recommended):** Delete `internal/graphio/legacy_ingest.go`, `WithLegacyIngestCompatibility()`, `RegisterLegacyPayloads`, `legacyvocab` mirror (`internal/vocabulary/registration.go:9,141-148`), `legacyManagedLookup` (`internal/boot/components.go:368-421`), and `Engine.legacyPayloads`. Remove `WithLegacyIngestCompatibility()` from all callers (`boot`, `cmd/bellweather-{smoke,surface-stack}`, integration tests). Add explicit tests verifying both `GetEntityExact` and `GetEntities` reject malformed source-less triples (`lifecycle.unrelated.value`, `world.transition.label`).
  - *Cost:* Pure deletion + targeted negative tests. *Blast radius:* `internal/{graphio,payload,vocabulary,boot}` + `cmd/` + integration tests. *Forecloses:* Talking to legacy `semstreams` `graph-ingest` from `graphio.Store`.
- **Option B:** Keep `WithLegacyIngestCompatibility()` until `#8`.
  - *Cost:* Violates `#issuecomment-7518420098` and `#issuecomment-7532281648`. *Forecloses:* Proving native source validation in `#7`.
- **Adopter seam:** `graphio.NewStore(seClient)` is strictly native SemEngine; malformed source-less triples fail closed on every read path.

### D4. Rule preflight hardening (`OnDeadline`/`cron` + `MechanicSpec.RollBands()`)
- **Option A (Recommended):** Add `MechanicSpec.RollBands() []OutcomeBand` (`internal/vocabulary/resolution.go`) and cross-validate `turn-sequencing.json`'s `turn.roll.band` `in` set against `MechanicSpecFor(Mechanic2d6PbtaV1)` in `internal/rulepack/pack.go:404-415`. Update `internal/world/rulescope.go` and `internal/boot/rules.go` (`bindSelectedMechanicsActions`, `selectedMechanicsProjection`, `definitionMutatesGraph`) to walk `definition.OnDeadline` alongside all other action slices, explicitly refuse `type: "cron"` and wall-clock `deadline`/`on_deadline` in untrusted world packs under reactive pacing, and drop retired `deny`/`related_patterns` allowances that `SemEngine` `rule.Load` refuses.
  - *Cost:* ~80 LOC + unit tests. *Blast radius:* `internal/{vocabulary,rulepack,world,boot}` + tests. *Forecloses:* Untrusted world packs bypassing projection binding or burning idle cost via wall-clock timers.
- **Option B:** Walk `OnDeadline` only in `boot/rules.go` and leave `turn.roll.band` on `vocabulary.RollBands()`.
  - *Cost:* Leaves `world` package loader weaker than boot and misses § 3 guardrail 3. *Forecloses:* Multi-band mechanic sync before `#15`.
- **Adopter seam:** World mechanics JSON files stay `type: "expression"` without `deadline`/`on_deadline`; new mechanics register `RollBands()` on `MechanicSpec`.

## Risks / Trade-offs

- **`cmd/bellweather-surface-stack` bridge:** `cmd/bellweather-surface-stack` still runs `semstreams` `graph-query`/`graph-gateway` against `SemEngine` `graph-ingest`/`graph-index` until `#8`; its compile surface stays green, while full GraphQL surface cutover belongs to `#8`.
- **Rule action `Body` mutation:** Rewriting `remove_triple`/`update_triple` to `reconcile_predicates` in `boot/rules.go` must re-encode the JSON object and re-decode via `rule.DecodeDefinition` so `Action.Body` and core fields stay identical.

## Migration Plan

1. Bump `semengine` in `go.mod` (`D1`) and `internal/world/compat.go`.
2. Delete `#5` bridges (`D3`) and migrate `internal/{vocabulary,payload,caseflow,rulepack,world}` (`D2`, `D4`).
3. Migrate `internal/boot`, `internal/testinfra`, `internal/e2e`, `internal/stage`, integration tests, and `cmd/bellweather-*` callers (`D2`, `D3`, `D4`).
4. Run `task verify`, `task mutate:check`, `task test:integration`, `task test:pipeline`, and `task test:recovery`; archive after review approval.

## Open Questions

- **D1 (`v0.1.0-alpha.15` vs `v0.1.0-alpha.14`):** Needs owner/judge confirmation — `#issuecomment-7532281648` named `v0.1.0-alpha.14` before `v0.1.0-alpha.15` shipped `#905` (stream-lane `updated_at`) and `#903` (readiness staleness gauge); we recommend `v0.1.0-alpha.15`.

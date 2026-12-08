# Tasks: Migrate Rule Packs, Lifecycle Workflows, and Boot Composition to SemEngine

## 1. Proposal Approval

- [ ] 1.1 Hold: OPEN-Q proposal awaits owner approval. Premise: `openspec/changes/semengine-rules-lifecycle-boot/{proposal.md,design.md,specs/*/spec.md}` drafted on `design` track; D1 asks whether to pin `semengine v0.1.0-alpha.15` (recommended) or `v0.1.0-alpha.14` (`#issuecomment-7532281648`). Acceptance: `Approved-by:` or `Judged-by:` recorded matching `spec:queue` SHA-256 digest and hold removed in one commit.

## 2. Substrate Bump & Legacy Shim Deletion

- [ ] 2.1 Bump `github.com/c360studio/semengine` in `go.mod` (`go.mod:21`) to the approved tag (`v0.1.0-alpha.15` or `v0.1.0-alpha.14`) and update `EngineVersion` in `internal/world/compat.go:22`. Acceptance: `go test -race ./internal/world -run TestEngineVersion` passes and fixture `manifest.yaml` `engine_compat` admits the pinned tag.
- [ ] 2.2 Delete `internal/graphio/legacy_ingest.go`, `WithLegacyIngestCompatibility()`, and all legacy fallbacks in `internal/graphio/store.go:132,156-163,299,380,572,621`; add unit tests verifying both `GetEntityExact` and `GetEntities` reject malformed source-less records (`lifecycle.unrelated.value` and `world.transition.label`). Acceptance: `go test -race ./internal/graphio/...` passes with zero legacy bridge symbols remaining.
- [ ] 2.3 Delete `legacyvocab` mirroring from `internal/vocabulary/registration.go:9,141-148` and `RegisterLegacyPayloads` + adapters from `internal/payload/registry.go:12-14,124-219`; update `internal/payload/worldentity_test.go` and `internal/vocabulary/registration_test.go` to `SemEngine`; keep `cmd/bellweather-surface-stack/main.go:137-141` compiling with a local `semstreams/payloadregistry` (`semstreams/message.RegisterPayloads`) until `#8`. Acceptance: `go test -race ./internal/vocabulary/... ./internal/payload/... ./cmd/bellweather-surface-stack/...` passes.

## 3. Rule Packs, Case Lifecycle, and World Preflight

- [ ] 3.1 Add `MechanicSpec.RollBands() []OutcomeBand` in `internal/vocabulary/resolution.go:17-67` and migrate `internal/caseflow/{caseflow.go,caseflow_test.go}` to `semengine/pkg/lifecycle`. Acceptance: `go test -race ./internal/vocabulary/... ./internal/caseflow/...` passes.
- [ ] 3.2 Migrate `internal/rulepack/{pack,config,caseflow}.go` and tests to `semengine/processor/rule`, `semengine/component`, `semengine/graph`, `semengine/message`: decode `Action.Body` for subject/properties, replace `EntityWatchBuckets` with one `ENTITY_STATES` `kv-watch` input (`Keys: nil, History: false`) + `graph_mutations` output, validate with `rule.DecodeDefinition` + `rule.Load`, refuse `on_deadline`/`actions` in turn sequencing, and cross-validate `turn.roll.band` `in` against `MechanicSpec.RollBands()`. Acceptance: `go test -race ./internal/rulepack/...` passes, including drifted roll-band and `on_deadline` refusal tests.
- [ ] 3.3 Migrate `internal/world/{package,rulescope}.go` and `rulescope_test.go` to `semengine/processor/rule` (`DecodeDefinition`/`Load` + `Action.Body` inspection): walk `OnDeadline`, refuse `type: "cron"` and wall-clock `deadline`/`on_deadline` under reactive pacing, and drop retired `deny`/`related_patterns` allowances. Acceptance: `go test -race ./internal/world/...` passes with `cron`/`on_deadline` refusal coverage.

## 4. Boot Composition & Test Harnesses

- [ ] 4.1 Migrate `internal/boot/{components,engine,rules,checks,experience,streams}.go` and unit tests to `SemEngine` (`graph-ingest`, `graph-index`, `objectstore`, `processor/rule`, `pkg/lifecycle`, `service.ComponentManager`, `config.NewStreamsManager`, `composition.Validate`): register `caseflow.Workflow()` before `rule.RegisterWith`, drop `ports.outputs` on `graph-{ingest,index}`, remove `legacyManagedLookup` and dual `Engine.client`/`Engine.legacyPayloads`, walk `OnDeadline` + refuse `cron`/`deadline` in `boot/rules.go` (rewriting `Action.Body` + re-decoding), and poll `graph.BucketGraphStatus` / `readiness.RuleKey(rulepack.PackID)`. Acceptance: `go test -race ./internal/boot/...` (unit) passes including `composition.Validate` and `on_deadline`/`cron` preflight tests.
- [ ] 4.2 Migrate `internal/testinfra/harness.go` and all integration harnesses (`boot`, `e2e`, `stage`, `campaign`, `companion`, `dice`, `effect`, `egress`, `gateway`, `ledger`, `persona`, `playersocket`, `scene`, `turn`, `cmd/bellweather-{smoke,surface-stack}`) to `SemEngine` `graph-{ingest,index}`, `nats:2.15.3-alpine`, and native `graphio.NewStore` (removing all `WithLegacyIngestCompatibility()` calls). Acceptance: `go build ./...` compiles cleanly with zero `semstreams` imports outside `cmd/bellweather-surface-stack` and `internal/ledger/purity_test.go` forbidden list.

## 5. Verification & Mutation Checks

- [ ] 5.1 Run non-destructive mutation checks (`task mutate:check`) on new/modified non-trivial logic (`rulepack` roll-band sync, `world`/`boot` `on_deadline`+`cron` preflight, `graphio` native source validation) and run full gates: `task verify`, `task test:integration`, `task test:pipeline`, and `task test:recovery` with zero skips. Acceptance: all gates pass with zero skips and mutation checks report `detection`.

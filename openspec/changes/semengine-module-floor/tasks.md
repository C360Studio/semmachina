## 1. Approval & Module Floor

- [ ] 1.1 Hold: OPEN-Q proposal awaits owner approval (`proposal.md` + `design.md` + `specs/world-loading/spec.md` at `ateam state spec-queue` digest).
- [ ] 1.2 Add `github.com/c360studio/semengine v0.1.0-alpha.11` and align `go 1.26.11` in `go.mod` (`go.mod:3-6`, `semengine@v0.1.0-alpha.11/go.mod:3`). Acceptance: `go list -m github.com/c360studio/semengine` reports `v0.1.0-alpha.11`.
- [ ] 1.3 Update `internal/world/compat.go:12,22` (`EngineModulePath`, `EngineVersion`) and fixture `engine_compat` ranges (`fixtures/worlds/{starter,bellweather-maze}/manifest.yaml`, `internal/world/*_test.go`). Acceptance: `go test -race ./internal/world/...` passes including `TestEngineVersion_MatchesTheGoModRequireDirective`.

## 2. Vocabulary, ADR-102 Entity IDs, and Projection Contracts

- [ ] 2.1 Migrate `internal/vocabulary` (`world.go:355,434-474`, `registration.go:104-133`, `predicates.go:133-167`) to `semengine/{pkg/types,vocabulary}`: ADR-102 `ComposeEntityID`/`SiblingTypePrefix`, `CampaignTemplateID`, `CorePack()` + `vocabulary.RegisterPack` (with temporary `// shortcut:` `semstreams/vocabulary` mirror for `#7`), and replace AST-only predicate check in `closure_test.go:34-187` with Go-constant ↔ `CorePack` bijection test. Acceptance: `go test -race ./internal/vocabulary/...` passes and fails when a predicate or `RuleOpaque` flag is mutated.
- [ ] 2.2 Migrate `internal/projectioncontract/contracts.go:71-111` to `semengine/pkg/projection`, update entity patterns to ADR-102 (`*.*.*.<domain>.<type>.*`), add `CampaignTemplateID` to `CampaignBirthContract`, and keep multi-contract `turn`/`campaign` contracts hand-declared and valid under `semengine/pkg/projection/contract.Validate()`. Acceptance: `go test -race ./internal/projectioncontract/...` passes.

## 3. Leaf Packages, Revision Fencing, and Explicit Payload Registration

- [ ] 3.1 Migrate `internal/payload` (`registry.go:24-85`, `*.go`) to `semengine/{message,payloadregistry,pkg/types,vocabulary}` and replace `payloadbuiltins.Register` across `cmd/` and `internal/` with explicit `message.RegisterPayloads` + `objectstore.RegisterPayloads` (keeping thin `// shortcut:` boundary shims only where `semstreams` processors remain for `#6–#8`). Acceptance: zero `payloadbuiltins` references remain; `go test -race ./internal/payload/...` passes.
- [ ] 3.2 Migrate `internal/graphio` (`store.go:175-190,510-571`, `retry.go`), `internal/dice` (`resolver.go:9-28`), and `internal/content` (`store.go:12-14`, `managed.go:10-12`, `ref.go`) to `semengine/{graph,message,natsclient,pkg/errs,pkg/projection,pkg/types,storage,storage/objectstore,component,vocabulary}`. Wire `ReconcileMutation.ExpectedRevision` (`GetEntityExact`, `ReconcileAt`, `ErrRevisionConflict` wrapping `MutationRevisionConflict`) and verify `birthMatches` against `semengine` `graph-ingest`'s operational `EntityIndexingProfile` triple. Acceptance: `go test -race ./internal/graphio/... ./internal/dice/... ./internal/content/...` passes with mutation-checked tests for `ExpectedRevision` conflict handling and `birthMatches`.
- [ ] 3.3 Update pure-data callers (`internal/{accusation,campaign,caseflow,companion,effect,egress,epistemic,gateway,knowledge,ledger,persona,playersocket,resume,rulepack,scene,stage,turn,world}`, `cmd/*`, `internal/boot`, `internal/testinfra`, `internal/e2e`) for ADR-102 IDs, `campaign.template.id`, and `semengine` leaf types, isolating temporary `// shortcut:` shims strictly at `#6–#8` processor seams. Acceptance: `task verify` passes with zero warnings or skips; Docker graph/content/dice integration tests pass.

## 4. Verify & Close

- [ ] 4.1 Run `task verify` (`ateam:doctor`, `lint`, `build`, `spec:check`, `test:unit`, `frontend:test`), mutation check (`task mutate:check`) on new/modified non-trivial logic, and Docker integration tests for touched NATS/graph seams.
- [ ] 4.2 Archive `openspec/changes/semengine-module-floor` to `openspec/changes/archive/<date>-semengine-module-floor/` in one docs-only commit after approving review record.

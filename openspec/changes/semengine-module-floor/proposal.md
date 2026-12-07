# SemEngine Module Floor, Vocabulary, Transport, and Payload Registration

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:d6c594653377

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Incremental dual-substrate bridge during cutover.** Triggered because leaf packages move to
  SemEngine while agentic, rule, and surface processors still run on SemStreams until issues #6–#8.
  Temporary bridges are scoped to the live legacy processor or registry consumers and derive any
  legacy registrations from the same core definitions until #6–#8 remove them.
- **Entity addresses follow the new six-part deployment layout.** Triggered by adopting SemEngine's
  identity contract. New instances drop the hardcoded product segment, use configured deployment
  authority, group entities by domain and type, update starter rule patterns, and store template
  provenance on the campaign record. Before cutover of an existing instance, establish how its
  campaign facts and references survive, or obtain an explicit owner decision accepting a fresh
  start.
- **Core vocabulary declared as a single Go-built pack.** Triggered by moving predicate and entity
  type registration to SemEngine's atomic pack loader at the composition root. All core terms stay
  compile-checked in Go and verified by a bijection test until external world packs arrive later.
- **Additive revision-fenced graph writes without extra error wrappers.** Triggered by wiring
  SemEngine's expected-revision conflict check on graph updates. Callers pass an authoritative read
  revision when needed and inspect the preserved typed conflict error directly, while real-ingest
  tests verify protected facts reject unauthorized writes.

## Why

`go.mod` still pins Go `1.26.4` and `semstreams v1.0.0-beta.160`, using removed aggregator helpers
(`payloadbuiltins.Register`) and the legacy entity-ID order. Issue #5 establishes the `semengine`
(`v0.1.0-alpha.11`, Go `1.26.11`) module floor, ADR-102 entity IDs, declarative `PackSpec`
vocabulary registration, explicit payload registration, and revision-fenced `graphio` mutations so
issues #6–#8 can migrate personas, rules/boot, and the surface stack cleanly.

## What Changes

- Add `github.com/c360studio/semengine v0.1.0-alpha.11` and `go 1.26.11` to `go.mod` (retaining
  `semstreams` temporarily until #8).
- Update `internal/world/compat.go` and fixture `manifest.yaml` `engine_compat` ranges for
  `semengine v0.1.0-alpha.11`.
- Migrate `internal/{vocabulary,payload,dice,graphio,projectioncontract,content}` and pure-data
  callers to `semengine` packages; replace `payloadbuiltins.Register` with explicit registrations.
- Adopt ADR-102 6-part IDs (`org.platform.system.domain.type.instance`), starter rule patterns,
  `campaign.template.id`, `vocabulary.RegisterPack` at the composition root, `closure_test.go`
  bijection check, `ExpectedRevision` fencing, and real-ingest protected-predicate write verification.

## Track

`design`: modifies a `world-loading` spec Requirement, touches multiple capabilities and exported Go
packages, and updates durability/revision-fenced graph mutation behavior (`graphio`).

## Non-goals

- Game-repo scope only; no SemEngine upstream ask is required (`v0.1.0-alpha.11` verified in cache).
- Migrating agentic/persona packages (#6), rule/lifecycle/boot processors (#7), or GraphQL surface
  and removing `semstreams` from `go.mod` (#8).
- External `semvocab/shacl` RPG ruleset packs (#15) or migrating existing persisted campaign data.

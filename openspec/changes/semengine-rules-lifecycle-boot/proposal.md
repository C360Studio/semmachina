# Migrate Rule Packs, Lifecycle Workflows, and Boot Composition to SemEngine

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:f3d05fe2ac38

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Pin the substrate module to the owner-ruled pre-release tag.** Triggered because the substrate moved past the earlier floor pin and the owner named the exact target pre-release tag for this cutover. Choosing the alternative adopts a newer pre-release tag ahead of the final surface cutover for non-blocking timestamp and staleness improvements.
- **Move boot composition, rules, lifecycle, and test harnesses onto the native substrate with offline validation.** Triggered because graph ingestion, indexing, object storage, rule evaluation, and case lifecycle still boot through the legacy runtime. The composition root validates the combined manifest once with `composition.Validate` while retaining exact cross-barrier checks, runs `StepGraph` and `StepAgentic` under `ComponentManager` and manages the single admitted `rule-processor` barrier directly at `StepRules` (because `SemEngine v0.1.0-alpha.14` `ComponentManager` rejects `rule-processor` without `graph-ingest` in the same manager while `StepGraph` must start before `StepWorld` and `StepRules`), wires case lifecycle into the rule factory before processor construction, preserves acknowledged stream outputs and explicit world-scoped rule patterns, keeps both trajectory and content on the single logical store, and moves integration harnesses to the newer broker image.
- **Delete all temporary legacy graph, payload, vocabulary, and boot compatibility bridges.** Triggered by the greenfield cutover ruling once the live graph and lifecycle processors switch to the new substrate. Native exact and batch reads fail closed on malformed source-less records without backfilling legacy lifecycle sources, no legacy payload or vocabulary mirrors remain, and the surface command drops its unused legacy payload registry until the next issue migrates the read surface.
- **Harden world rule preflight for wall-clock timers and synchronize turn roll bands with the mechanic contract.** Triggered by the new rule engine's deadline and scheduled-tick features and the need to keep turn routing in lockstep with resolution mechanics. Untrusted world packs cannot declare wall-clock deadlines or scheduled ticks under reactive pacing at any admission boundary, retired rule forms are rejected by the strict native loader, and turn routing validates its roll bands directly against the mechanic specification while preserving all existing world-rule and turn-failure guarantees.

## Why

`internal/{rulepack,caseflow,world,boot,testinfra}` and legacy bridges in `internal/{graphio,payload,vocabulary}` still run on `semstreams v1.0.0-beta.160` (`graph-ingest`, `graph-index`, `objectstore`, `processor/rule`, `pkg/lifecycle`, `service.ComponentManager`, and NATS `2.14.4`). Issue #7 migrates rule packs, lifecycle workflows, boot composition, and test harnesses to `SemEngine` `v0.1.0-alpha.14` (`processor/rule` `RegisterWith` + `on_deadline`/`cron`, `DeclarePorts` without `ports.outputs`, `composition.Validate`, and NATS `2.15.3`), deletes all temporary `#5` compatibility shims per `#issuecomment-7518420098` and `#issuecomment-7532281648`, and lands the § 3 guardrail 3 and § 5.3 preflight checks from `docs/proposals/semvocab-ruleset-packs.md`.

## What Changes

- Pin `github.com/c360studio/semengine` to `v0.1.0-alpha.14` in `go.mod` and update `internal/world/compat.go` `EngineVersion`.
- Migrate `internal/{rulepack,caseflow,world,boot,testinfra}` and integration harnesses to `SemEngine` `graph-ingest`, `graph-index`, `objectstore`, `processor/rule`, `pkg/lifecycle`, `service.ComponentManager`, `config.NewStreamsManager`, `composition.Validate`, and `nats:2.15.3-alpine`, retaining JetStream stage outputs and explicit org/world-prefixed effective rule patterns.
- Delete `internal/graphio/legacy_ingest.go`, `WithLegacyIngestCompatibility()`, `RegisterLegacyPayloads`, `legacyvocab` mirroring, and `legacyManagedLookup`; verify native exact and batch reads reject malformed source-less records (`lifecycle.unrelated.value`, `world.transition.label`); drop the unused legacy payload registry from `cmd/bellweather-surface-stack` `startReadSurface` and exercise its startup/readiness path.
- Update `internal/world/rulescope.go` and `internal/boot/rules.go` to walk `OnDeadline`, refuse `cron`/`deadline` in untrusted world packs under reactive pacing, and cross-validate `turn-sequencing.json`'s `turn.roll.band` `in` set against `MechanicSpec.RollBands()`.

## Track

`design`: modifies Requirements across `runtime-composition`, `world-loading`, `turn-sequencing`, and `graph-projection-writes`, touches `internal/boot/`, and changes durability/lifecycle/readiness boot wiring.

## Non-goals

- Game-repo scope only; no `SemEngine` upstream ask is required (`v0.1.0-alpha.14` verified in `GOMODCACHE`).
- Migrating `cmd/bellweather-surface-stack` (`graph-query`/`graph-gateway`), `output/websocket`, or removing `github.com/c360studio/semstreams` from `go.mod` (`#8`).
- External `semvocab/shacl` RPG ruleset packs (`#15`) or migrating legacy persisted `semstreams` campaign state (greenfield ruling).

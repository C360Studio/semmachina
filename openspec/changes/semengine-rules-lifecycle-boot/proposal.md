# Migrate Rule Packs, Lifecycle Workflows, and Boot Composition to SemEngine

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Adopt the newest substrate release with write-time and staleness fixes.** Triggered because a newer substrate release landed right before this cutover with a fix that stamps write timestamps on newly imported entities and adds steady-load readiness staleness metrics, with zero compile churn here. Choosing the alternative keeps the earlier pre-release tag named in the issue comment and defers those fixes to the final surface cutover.
- **Move boot composition, rules, lifecycle, and test harnesses onto the native substrate with offline validation.** Triggered because graph ingestion, indexing, object storage, rule evaluation, and case lifecycle still boot through the legacy runtime. The composition root validates the full component manifest offline before starting any barrier, watches the live entity store with per-rule patterns, wires case lifecycle directly into rule registration, and moves integration tests to the newer broker image while keeping the surface command compiling until the next issue.
- **Delete all temporary legacy graph, payload, vocabulary, and boot compatibility bridges.** Triggered by the greenfield cutover ruling once the live graph and lifecycle processors switch to the new substrate. Native exact and batch reads fail closed on malformed source-less records rather than backfilling legacy lifecycle sources, and no legacy payload or vocabulary mirrors remain in internal packages.
- **Harden world rule preflight for wall-clock timers and synchronize turn roll bands with the mechanic contract.** Triggered by the new rule engine's deadline and scheduled-tick features and the need to keep turn routing in lockstep with resolution mechanics. Untrusted world packs cannot declare wall-clock deadlines or scheduled ticks under reactive pacing, retired rule actions and related-entity patterns are rejected at load, and turn routing validates its roll bands directly against the mechanic specification.

## Why

`internal/{rulepack,caseflow,world,boot,testinfra}` and legacy bridges in `internal/{graphio,payload,vocabulary}` still run on `semstreams v1.0.0-beta.160` (`graph-ingest`, `graph-index`, `objectstore`, `processor/rule`, `pkg/lifecycle`, `service.ComponentManager`, and NATS `2.14.4`). Issue #7 migrates the rule packs, lifecycle workflows, boot composition, and test harnesses to `SemEngine` (`processor/rule` `RegisterWith` + `on_deadline`/`cron`, `DeclarePorts` without `ports.outputs`, `composition.Validate`, and NATS `2.15.3`), deletes all temporary `#5` compatibility shims per `#issuecomment-7518420098` and `#issuecomment-7532281648`, and lands the § 3 guardrail 3 and § 5.3 preflight checks from `docs/proposals/semvocab-ruleset-packs.md`.

## What Changes

- Bump `github.com/c360studio/semengine` in `go.mod` (`v0.1.0-alpha.15` recommended; `v0.1.0-alpha.14` alternative) and update `internal/world/compat.go` `EngineVersion`.
- Migrate `internal/{rulepack,caseflow,world,boot,testinfra}` and integration harnesses (`boot`, `e2e`, `stage`, and package integration tests) to `SemEngine` `graph-ingest`, `graph-index`, `objectstore`, `processor/rule`, `pkg/lifecycle`, `service.ComponentManager`, `config.NewStreamsManager`, `composition.Validate`, and `nats:2.15.3-alpine`.
- Delete `internal/graphio/legacy_ingest.go`, `WithLegacyIngestCompatibility()`, `RegisterLegacyPayloads`, `legacyvocab` mirroring, and `legacyManagedLookup`; verify native exact and batch reads reject malformed source-less records (`lifecycle.unrelated.value`, `world.transition.label`); keep `cmd/bellweather-surface-stack` compiling cleanly for `#8`.
- Update `internal/world/rulescope.go` and `internal/boot/rules.go` to walk `OnDeadline`, refuse `cron`/`deadline` in untrusted world packs under reactive pacing, and cross-validate `turn-sequencing.json`'s `turn.roll.band` `in` set against `MechanicSpec.RollBands()`.

## Track

`design`: modifies Requirements across `runtime-composition`, `world-loading`, `turn-sequencing`, and `graph-projection-writes`, touches `internal/boot/`, and changes durability/lifecycle/readiness boot wiring.

## Non-goals

- Game-repo scope only; no `SemEngine` upstream ask is required (`v0.1.0-alpha.14` and `v0.1.0-alpha.15` verified in `GOMODCACHE`).
- Migrating `cmd/bellweather-surface-stack`, `graph-query`, `graph-gateway`, `output/websocket`, or removing `github.com/c360studio/semstreams` from `go.mod` (`#8`).
- External `semvocab/shacl` RPG ruleset packs (`#15`) or migrating legacy persisted `semstreams` campaign state (greenfield ruling).

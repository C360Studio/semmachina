# ADR-001: SemEngine substrate and the persona execution boundary

**Status:** Accepted 2026-12-07 (issue #4; proposal `semengine-foundation-docs`, judged
`sha256:b0e6986170fb`). **Applies to:** milestone "SemEngine & Agentic Cutover" (#4 → #9).

## Context

SemMachina builds on `github.com/c360studio/semstreams v1.0.0-beta.160`, the transitional pin in
`go.mod`. The target substrate is `github.com/c360studio/semengine`, verified here at
`v0.1.0-alpha.11` in `$(go env GOMODCACHE)`. SemEngine is built by extracting admitted packages from
SemStreams and owns two halves: a live semantic knowledge graph (ingest, index, query, vocabulary,
fusion, a tier ladder where tier 0 needs no external provider) and durable execution (rules,
lifecycle, replay). Everything else is a consumer adapter (`semengine/AGENTS.md`).

SemEngine therefore ships none of the six SemStreams agentic/persona packages SemMachina imports
today. At `alpha.11` there is no `agentic/`, `persona/` or `model/wire/` directory, and
`processor/` holds only `graph-{clustering,embedding,index,ingest,lexical,query}` and `rule`.

### Inventory (measured 2026-12-07 at `6065dcd`)

48 import lines across 39 Go files: 20 lines in 17 production files, 28 in test files.

| SemStreams package | Production importers | Test files |
| --- | --- | --- |
| `agentic` | `internal/companion/executor.go`; `internal/persona/{casekeeper,narration,schema,spec,verdict}.go`; `internal/stage/{companion,loopfailure,spawn}.go` | 18 |
| `persona` | `internal/boot/{engine,experience,world}.go`; `internal/world/{catalog,package}.go` | 2 |
| `model/wire` | `internal/mockmodel/handler.go` | 3 |
| `processor/agentic-loop` | `internal/boot/components.go` | 1 |
| `processor/agentic-model` | `internal/boot/components.go` | 2 |
| `processor/agentic-tools` | `internal/boot/{components,engine}.go`; `internal/persona/register.go` | 2 |

What they carry today: tool definitions, calls and results (`agentic`); the broker-global
`PERSONAS` store seeded at boot (`persona`, `internal/boot/world.go` `seedPersonas`); the
loop/model/tool processors composed in `internal/boot/components.go`; and the mock model's wire
format (`model/wire`).

## Decision

1. **SemMachina owns bounded persona execution and the world-scoped persona store on SemEngine.**
   SemEngine stays free of agentic runtime (its Tier 2 stays reserved). The runner is narrow: one
   persona request per stage trigger, schema-validated terminal tools from a closed registered
   vocabulary (M2), explicit iteration caps and cap-exhaustion exits (M5), and every model call
   evented and attributable (M7). The persona store is scoped to the world instance, replacing
   broker-global `PERSONAS`.
2. **Reuse an individual SemTeams piece when it fits.** Each candidate is judged on its own: it
   must satisfy M2, M5 and M7 unchanged and must not pull a SemTeams runtime in behind it.
   No piece is adopted by this ADR; #6 records each reuse decision.
3. **Legacy SemStreams agentic code is unverified reference.** Audit it line by line and re-derive
   any behavior selected for reuse; never port or cherry-pick a file unread.
4. **Persona terminal-tool schemas and executors accept an injected `VerdictContract` Go value.**
   Today `verdictToolDefinition()` (`internal/persona/schema.go:144`) is static and
   `VerdictExecutor` (`internal/persona/verdict.go:70`) checks against package constants. After #6
   the composition root builds one `VerdictContract` at boot and passes it to both the schema and
   the executor, so they cannot disagree. Its enums, property lists and bound descriptions are
   sorted canonically at build time, so Go map order never changes the serialized tool definition
   and LLM prefix caching holds (`docs/proposals/semvocab-ruleset-packs.md` § 3, guardrail 4).
   The outer `submit_verdict` envelope and executor-injected turn identity stay engine-fixed.
5. **One vocabulary stack per world process.** SemEngine's predicate and entity-type registries
   are process-global (`vocabulary/registry.go`), filled in order by `vocabulary.RegisterPack`
   (`vocabulary/pack.go:237`) at the composition root, with `RuleOpaque` latching monotonically.
   That matches SemMachina's instance-per-world boundary: one active world and its selected
   ruleset per OS process. Running two worlds with different packs in one process is out of scope
   until SemEngine offers a scoped registry, which would be an upstream ask.

### Entity IDs: transitional convention and ADR-102 target

| Position | Transitional pin (today) | SemEngine ADR-102 target |
| --- | --- | --- |
| Order | `org.platform.domain.system.type.instance` | `org.platform.system.domain.type.instance` |
| 1 `org` | `<org>` | `platform.org` from config |
| 2 `platform` | constant `semmachina` (`vocabulary.PlatformSegment`) | `platform.id` from config, the deployment authority; never a product name |
| 3 | `<world_ns>` (in the domain slot) | `system` = `<world_ns>`, the world instance producing the entity |
| 4 | `<template>` (in the system slot) | `domain`, from a registered `EntityDomainDelegation` |
| 5 `type` | entity kind or engine type segment | `type`, with 4–5 matching `EntityTypeSpec.DomainType` (e.g. `world.character`, `mystery.case`) |
| 6 `instance` | template-local ID | leaf ID |

Today's composition is `internal/vocabulary/world.go` `ComposeEntityID`, and rule/contract
patterns such as `*.semmachina.*.*.turn.*` depend on it. The target layout is
`semengine/pkg/types/entity_id.go:72-104`. Under the target, template provenance is no longer an ID
position: it becomes a fact on the `campaign` entity. This ADR does not decide how or when
persisted IDs are rewritten; that migration strategy belongs to the cutover work (#5–#7).

## Consequences

- #5–#9 can remove each SemStreams import against a named owner: graph/rule/lifecycle imports map
  to SemEngine packages; the six agentic/persona packages map to SemMachina-owned code or an
  individually audited SemTeams piece.
- The broker-global `PERSONAS` limitation in the founding proposal goes away with the
  world-scoped store; instance-per-world remains the MVP boundary for the vocabulary reason above.
- `VerdictContract` injection makes rule-pack-specific verdict schemas possible without new Go
  per ruleset, at the price of a boot-time build step that must be deterministic and tested for
  byte-identical output.
- Not verified here: SemTeams sources (not in the module cache), and SemEngine behavior beyond the
  files cited. Each cutover issue re-verifies its own surface at the tag it pins.

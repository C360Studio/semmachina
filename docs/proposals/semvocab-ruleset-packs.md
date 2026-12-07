# Declarative TTRPG Ruleset Packs on `SemEngine` (`semvocab` + `shacl`)

**Status:** Architectural research brief and `/coordinate` implementation reference for Milestones 1–3 (`#4`, `#5`,
`#6`, `#7`, `#14`, `#15`), verified against `semengine@v0.1.0-alpha.11` and `semvocab@v0.2.2` in `GOMODCACHE`.
Authorizes no Milestone 1–2 scope expansion beyond the seam guardrails named below.

**Date:** 2026-12-07.

## 1. Thesis and Boundary

`github.com/c360studio/semvocab` (`v0.2.2`) and its ahead-of-time bounded `semvocab/shacl` compiler fit **half** of a
tabletop RPG ruleset cleanly and must stay out of the **other half**:

- **`semvocab` + `semvocab/shacl` owns single-entity state grammar:** entity types (`<domain>.<type>`), character /
  item / clock / ability / condition property shapes, cardinalities (`sh:minCount`, `sh:maxCount`), closed string enums
  (`sh:in`), exact numeric bounds (`sh:minInclusive`/`sh:maxInclusive`), XSD regex patterns (`sh:pattern`), closed
  entity shapes (`sh:closed`), `pkg/projection` contracts (`1 DomainType -> 1 Contract`), and the closed mutation
  vocabulary exposed to the Adjudicator's terminal tool.
- **SemMachina Go gates own cross-entity & byte-budget checks:** `semvocab/shacl` validates one entity's complete
  candidate state in isolation (`(*Bundle).ValidateCandidateState`), so it deliberately rejects `sh:class`,
  `sh:nodeKind`, and `sh:maxLength` (`entity_id` predicates take cardinality only; `shacl/compile.go:477-483,
  539-550`). Referenced target-kind checks (`AllowsObjectKind` in
  [`internal/effect/plan.go`](../../internal/effect/plan.go)) and byte budgets (`MaxFactTextBytes`) remain Go gates in
  the world importer and effect applier.
- **Deterministic Go components and `processor/rule` own mechanics:** seeded dice math and band thresholds
  (`MechanicSpec` in [`internal/vocabulary/resolution.go`](../../internal/vocabulary/resolution.go)), ordered ability
  and condition resolution, reactive state thresholds, and clock advancement.
- **Agentic personas own prose exceptions:** natural-language traits, aspects, and situational rulings are read as
  fictional positioning by the Adjudicator, never compiled into `sh:sparql` or `sh:rule` (both rejected by
  `semvocab/shacl`) or VTT-style exception scripts.

### TTRPG standards posture (provenance-checked)

No universal machine-readable TTRPG character or ruleset schema won across the industry because class/level d20
games, percentile skill games, and narrative clock/aspect games are ontologically disjoint below "named actor with
traits and conditions." Practical interchange converged on **per-system JSON** (`5e-bits` / `Open5e` for CC-BY 5e
SRD data, Foundry VTT system data models, and Lancer's `lancer-data` catalog schemas), while legal/mechanical reuse
converged on **four to five open rule-family SRDs**:

1. **Powered by the Apocalypse & Forged in the Dark (CC-BY):** `2d6` summed bands or `Nd6` highest-die pools,
   Position/Effect stakes, Stress/Harm, and Progress Clocks.
2. **Chaosium Basic Roleplaying — BRP (ORC) & Gumshoe (CC-BY):** `d100` roll-under skills, Sanity/Stability, and
   investigative clues.
3. **Fate Core / Accelerated (CC-BY 4.0) & Year Zero Engine (Free League FTL):** narrative aspect tags and dice pools.
4. **OSR / `Cairn` (CC-BY-SA) & 5e SRD (CC-BY 4.0) / PF2e Remaster (ORC):** clean dungeon-crawl or familiar
   statblock/condition/spell catalogs—viable in SemMachina only as theater-of-the-mind adjudication, never 5ft-grid
   tactical VTT automation.

Four deterministic resolution kernels in Go (`sum-bands`, `pool-highest`, `roll-under`, `target-number`) plus
per-system `semvocab/shacl` packs cover these families without a universal uber-schema.

---

## 2. How `semengine/vocabulary` and `semvocab` Layer Under `instance-per-world`

Verified against `semengine@v0.1.0-alpha.11/vocabulary/{registry.go,pack.go}` and `semvocab@v0.2.2/shacl`:

1. **Process-global runtime registry, ordered pack layering (`vocabulary.RegisterPack`):**
   - `SemEngine`'s `predicateRegistry` and `entityTypeRegistry` are **process-global** (`vocabulary/registry.go:96-100`),
     read by `processor/rule` and `pkg/projection/contract.Validate()` via `vocabulary.RequireDeclaredPredicate`
     (`vocabulary/namespace_authority.go:30-38`). (`rule.RegisterWith` at `processor/rule/register.go:45` wires
     component extensions such as lifecycle into `component.Registry`, not a scoped vocabulary registry.)
   - At composition-root startup, packs load **sequentially in order** via `vocabulary.RegisterPack(pack, opts...)`
     (`vocabulary/pack.go:237-396`): e.g., `bfo-cco-core` → `semmachina-core` → `<selected-rpg-pack>` →
     `<optional-world-overlay>`.
   - **Staging & monotonic `RuleOpaque`:** `RegisterPack` stages and validates on a cloned map before committing
     atomically. Later packs amend non-empty scalar metadata (`Description`, `DataType`, `IRI`, `Projection`) and union
     `Superclasses`, while **`RuleOpaque` latches monotonically** (`if spec.RuleOpaque { meta.RuleOpaque = true }`,
     `pack.go:344-346`)—so no ruleset or world overlay can ever strip `RuleOpaque` off core prose or mystery-truth
     predicates.
   - **Alignment with `instance-per-world`:** Because `predicateRegistry` is process-global, one OS process hosts **one
     coherent RPG vocabulary stack**—matching SemMachina's standing `instance-per-world` invariant (`1 active campaign +
     selected ruleset = 1 process`, [`openspec/project.md`](../../openspec/project.md)). Meanwhile, `shacl.Compile` and
     `(*Bundle).ValidateCandidateState` read and write **zero** `SemEngine` registries (`shacl/compile.go:183-185`,
     `validate.go:74`), so pure SHACL compilation and candidate-state unit tests *can* run multiple RPG packs in
     `t.Parallel()`.
2. **ADR-102 6-part Entity-ID position shift (`semengine/pkg/types/entity_id.go:72-104`):**
   - `SemStreams` / legacy SemMachina ([`internal/vocabulary/world.go`](../../internal/vocabulary/world.go)) composed
     `org.platform.domain.system.type.instance` = `<org>.semmachina.<world_ns>.<template>.<type>.<instance>`.
   - **`SemEngine` ADR-102** fixes the order as **`org.platform.system.domain.type.instance`**:
     - `pos 1–2` (`org.platform`): deployment authority (`platform.org` / `platform.id`—never a hardcoded product name),
     - `pos 3` (`system`): producer / world instance (`<world_ns>`),
     - `pos 4–5` (`domain.type`): semantic taxonomy matching `EntityTypeSpec.DomainType` (`<domain>.<type>`, e.g.,
       `world.character`, `mystery.case`), which `semvocab/shacl` targets in `Contract.EntityPattern`
       (`*.*.*.<domain>.<type>.*`, `shacl/compile.go:751`) and `ValidateCandidateState` (`b.shapes[id.Domain+"."+id.Type]`,
       `shacl/validate.go:113`),
     - `pos 6` (`instance`): leaf local ID.
   - Template provenance therefore lives as a `campaign` entity fact rather than occupying position 4.

**Sequencing rule (Ponytail discipline):**
- **Milestone 1 (`#4`–`#9`, Cutover):** Keep `2d6-pbta/v1` behavior 1:1. Align Entity-ID positions with ADR-102 (`#4`,
  `#5`), register SemMachina's vocabulary via `vocabulary.PackSpec` / `RegisterPack` (`#5`), inject `VerdictContract` as
  an explicit Go value into `internal/persona` (`#4`, `#6`), and include `OnDeadline` / `cron` in rule preflight (`#7`).
- **Milestone 3 (`#15`–`#16`, Party Buildcraft):** Treat `#15` (`design` track) as the **`semvocab/shacl` adoption
  gate** for world/ruleset state shapes (`AbilitySpec`, stackable conditions, delve resources). Open-SRD system packs
  (FitD, BRP, 5e-lite) stay parked until after `#16`.

---

## 3. Dynamic Adjudicator Schema Mapping (`BuildVerdictContract`)

`Bundle` keeps its compiled shape slice private (`shacl/compile.go:83-94`), while `shacl.ShapeSet`, `shacl.Mapping`,
and `bundle.Pack()` are exported (`shacl/model.go:24-116`). Because `PredicateSpec.IsAlias` is for entity-ID resolution
rather than JSON field names (`vocabulary/registry.go:9-76`), short payload attribute/relation names derive cleanly from
the 3rd predicate segment (`domain.category.<property>`).

The outer envelope of `submit_verdict` ([`internal/persona/schema.go`](../../internal/persona/schema.go)) and turn
identity injection ([`internal/persona/verdict.go`](../../internal/persona/verdict.go)) remain **engine-fixed**:
`{scalars, modifiers, bands, rationale}`, executor-injected `TurnID`/`ActionID`/`SceneID`, and `*bool` `requires_roll`.
At boot, `BuildVerdictContract(packSpec, shapeSet, mapping, worldBoundsOverlay, mechanicSpec)` derives the interior:

| `submit_verdict` path | Source in `PackSpec` + `ShapeSet` + `Mapping` + `MechanicSpec` | Schema & Executor / Applier Contract |
|---|---|---|
| `scalars.*` | Verdict scalar enums + engine `requires_roll: bool` | Populates `scalars` enums; `Verdict.Triples()` projects these exact scalars onto the `turn` entity. |
| `modifiers` | `ModifierSource` (`sh:in`) + `MechanicSpec` reachability bounds ([`modifier.go`](../../internal/payload/modifier.go)) | Sets `source.enum`, `minimum`/`maximum`, `maxItems`, and reachability sum `[MinModifierTotal, MaxModifierTotal]`. |
| `bands.<band>` | `MechanicSpec.Bands()` (`auto` + roll bands) | Emits one `intentArraySchema` per band; executor checks `requires_roll` against declared band keys. |
| `set_attribute` | Mutable world `PropertyShape`s: `xsd:integer`, `sh:maxCount 1`, `sh:minInclusive`/`sh:maxInclusive` | Populates `attribute.enum` from `<property>`; renders `[min..max]` + allowed subject `domain_type`s in description. |
| `set_status` vs. `add/remove_condition` | Mutable world `PropertyShape`s: `xsd:string`, `sh:in (...)` | `sh:maxCount 1` → single-valued `set_status`; unbounded `maxCount` → multi-valued `add_condition`/`remove_condition` using [`plan.go`](../../internal/effect/plan.go)'s set-reconcile fold. |
| `move_entity` & `*_relationship` | Mutable world `PropertyShape`s mapped to `data_type: entity_id` + Go target-kind table | `world.location.current` → `move_entity`; multi-valued `entity_id` shapes → `relation.enum` with Go `AllowsObjectKind` checks in `EffectApplier`. |

### Four mandatory guardrails

1. **Flat JSON Schema (`Strict: false`, no nested `oneOf`):** Keep `bands` and `EffectIntent` flat objects; nested
   `oneOf` × bands × attributes causes provider 400s and degrades local GBNF decoders. `VerdictExecutor` enforces
   disjoint per-type fields and returns `ToolErrorInvalidArgs` for in-loop model self-correction.
2. **Explicit mutability allowlist:** A SHACL `PropertyShape` is **read-only** to the Adjudicator unless mapped to an
   effect-writable reconcile group and neither `RuleOpaque` nor protected/immutable.
3. **Sync `turn-sequencing` roll bands:** Derive `turn.roll.band` `in` values in
   [`turn-sequencing.json`](../../internal/rulepack/turn-sequencing.json) from `MechanicSpec.RollBands()` so 2-band or
   4-band mechanics never wedge in `resolving`.
4. **Canonical sorting for prompt-cache stability:** Sort every compiled enum, property list, and bound description
   deterministically at boot so Go map iteration never invalidates LLM prefix caches (~60% input cache assumption in
   [`fiction-first-rpg.md`](fiction-first-rpg.md)).

---

## 4. Two-Lane Retrieval (`BM25` + `mergedSearch`) and `on_deadline` Guardrail

### Two-lane context assembly (Issue `#14`)

1. **Lane 1 — Exact 1-Hop Room Truth ([`internal/scene/assembler.go`](../../internal/scene/assembler.go), ≤6 reads):**
   Unchanged. Hydrates `turn`, `scene`, `location`, `members`, and 1-hop `neighbours` (which automatically hydrates
   currently active `condition-spec` references and room-local clocks at zero search cost).
2. **Lane 2 — Bounded Compendium & Off-Screen Recall (`SemEngine` `mergedSearch`, $K \le 8$):** Combines Tier-0
   `graph-lexical` BM25 + Tier-1 embeddings to fetch candidate `skill-spec` (BRP), `spell-spec`/`condition-spec`
   (5e/buildcraft), `chronicle` lore vignettes, and off-screen faction `clock` entities (FitD).
   - **Why BM25 is load-bearing:** Dense embeddings cluster near-synonym game terms (*Grappled* vs. *Restrained*,
     *Charm* vs. *Fast Talk*) and wash out exact investigative nouns/timestamps. Include these pairs in `#14`'s corpus.
   - **Epistemic gate:** Scope every Lane 2 query by `world_ns` (`pos 3 system`) and audience eligibility *before*
     ranking so exact keyword hits never leak secret mystery truth or hidden clocks.

### Wall-clock `OnDeadline` vs. World-clock thresholds (Issues `#3`, `#4`, `#7`, `#15`)

In `semengine@v0.1.0-alpha.11/processor/rule/definition.go`, `Deadline` is a **wall-clock Go duration (`"1s"` to
`"720h"`)** after condition entry, firing `OnDeadline []Action`, while `Type: "cron"` runs wall-clock `Schedule` ticks:
- **Use `OnDeadline` / `cron` for:** operational stalled-turn recovery (`#3`), async turn-deadline warnings, and
  **scheduled-mode** ("living world") background faction/project clock ticks.
- **Never use wall-clock `OnDeadline` or `cron` for:** in-fiction durations (`1 round`, `10 rounds`, `until rest`) in
  **reactive** campaigns—otherwise buffs and conditions expire in real time while a solo creator reads narration,
  breaking zero-idle-cost and deterministic replay. Stamp `expires.at-tick` / phase predicates and clear via threshold
  rules when `campaign.clock` or `scene.phase` advances.

---

## 5. Verified Cutover & Buildcraft Checklist (`#4`, `#5`, `#7`, `#15`)

1. **ADR-102 Entity-ID & `RegisterPack` alignment (`#4`, `#5`):**
   - Adopt `org.platform.system.domain.type.instance` (`pos 1–2` from `platform.org`/`platform.id`, `pos 3` =
     `<world_ns>`, `pos 4–5` = `<domain>.<type>` matching `EntityTypeSpec.DomainType`), moving template ID to a
     `campaign` triple.
   - Register SemMachina's core predicates and entity types through `vocabulary.PackSpec` / `vocabulary.RegisterPack`,
     relying on monotonic `RuleOpaque` latching (`vocabulary/pack.go:344-346`) and keeping `*.ref` pointers
     rule-matchable.
2. **Engine vs. world `pkg/projection` contract split (`#5`, `#15`):**
   - Both `semengine/pkg/projection/contract.Validate()` (`contract.go:134-137`) and `semvocab/shacl.Compile`
     (`compile.go:694-697, 791-795`) forbid a predicate from appearing in both `BirthPredicates` and `Groups` inside one
     contract, and `shacl.Compile` emits **at most one contract per `domain_type`**.
   - Keep multi-contract engine bookkeeping entities (`turn`, `campaign`, including overlapping `TurnCompanionTrigger` /
     `TurnCompanionResult`) as hand-declared engine contracts; model RPG world types (`world.character`, `world.item`,
     `world.clock`, `world.ability`) as `1 DomainType -> 1 Contract` in `semvocab/shacl` (`#15`), keeping mutable
     attributes in `reconcile` groups rather than `birth`.
3. **Rule preflight for `OnDeadline` and `Type: "cron"` (`#7`):**
   - Update `bindSelectedMechanicsActions` and `definitionMutatesGraph` in
     [`internal/boot/rules.go`](../../internal/boot/rules.go) to walk `definition.OnDeadline` alongside `OnEnter`,
     `OnExit`, `WhileTrue`, `OnRecovery`, and `Actions`, and explicitly refuse `Type: "cron"` (and wall-clock
     `Deadline`) in untrusted world mechanics packs under reactive pacing.
4. **Graph mutation & write-seam checks (`#5`, `#12`):**
   - Wire `ReconcileMutation.ExpectedRevision` (`MutationRevisionConflict` in `pkg/projection/mutation_types.go:53,121`)
     for revision-fenced mutations, and verify `birthMatches` in [`internal/graphio/store.go`](../../internal/graphio/store.go)
     against `SemEngine` `graph-ingest`'s atomic-create operational triples and protected-predicate write seam.
5. **Anti-drift & determinism gates (`#5`, `#6`, `#15`):**
   - Replace AST-only scanning in [`closure_test.go`](../../internal/vocabulary/closure_test.go) with a bijection test
     between engine Go constants and `PackSpec`, plus a 100-iteration byte-identical `ToolDefinition` JSON test; keep
     versioned `MechanicSpec` and `RollGateMapping` functions in Go.

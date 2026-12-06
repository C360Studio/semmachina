# Declarative TTRPG Ruleset Packs on `SemEngine` (`semvocab` + `shacl`)

**Status:** Architectural research brief and `/coordinate` implementation reference for Milestones 1–3 (`#4`, `#5`,
`#6`, `#7`, `#14`, `#15`); authorizes no Milestone 1–2 scope expansion beyond the seam guardrails named below.

**Date:** 2026-12-06.

## 1. Thesis and Boundary

`github.com/c360studio/semvocab` and its ahead-of-time bounded `semvocab/shacl` compiler fit **half** of a tabletop
RPG ruleset cleanly and must stay out of the **other half**:

- **`semvocab` + `semvocab/shacl` owns state grammar:** entity kinds, character/item/clock/ability/condition property
  shapes, cardinalities (`sh:maxCount 1` vs. multi-valued sets), closed enums (`sh:in`), numeric bounds
  (`sh:minInclusive`/`sh:maxInclusive`), reference target classes (`sh:class`), `pkg/projection` reconcile contracts,
  and the closed mutation vocabulary exposed to the Adjudicator's terminal tool.
- **Deterministic Go components and `processor/rule` own mechanics:** seeded dice math and band thresholds
  (`MechanicSpec` in [`internal/vocabulary/resolution.go`](../../internal/vocabulary/resolution.go)), ordered ability
  and condition resolution, reactive state thresholds, and clock advancement.
- **Agentic personas own prose exceptions:** natural-language traits, aspects, and situational rulings are read as
  fictional positioning by the Adjudicator, never compiled into `sh:sparql` or VTT-style exception scripts.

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

## 2. Why `SemEngine` Changes the Timing

Today SemMachina maintains a bespoke, single-system SHACL equivalent in Go across
[`internal/vocabulary/world.go`](../../internal/vocabulary/world.go),
[`internal/vocabulary/attributes.go`](../../internal/vocabulary/attributes.go),
[`internal/world/authoring.go`](../../internal/world/authoring.go), and
[`internal/projectioncontract/contracts.go`](../../internal/projectioncontract/contracts.go).

Retiring `SemStreams` (`v1.0.0-beta.160`) in favor of `SemEngine` removes three blockers:

1. **Native target alignment:** `semvocab/shacl.Compile` compiles ahead of time directly into a `SemEngine`
   `vocabulary.PackSpec`, `pkg/projection` contracts, and a native `Validator` with zero global import side effects.
2. **Scoped registries (`RegisterWith`):** Replaces the process-global `ssvocab.RegisterPredicate` singleton in
   [`internal/vocabulary/registration.go`](../../internal/vocabulary/registration.go), allowing multiple ruleset packs
   and `t.Parallel()` tests in one process.
3. **Game-owned persona seam:** Because `SemEngine` excludes agentic runtime code, SemMachina owns its world-scoped
   persona store and injects a per-world `VerdictContract` directly into `VerdictExecutor` and `EffectApplier`.

**Sequencing rule (Ponytail discipline):**
- **Milestone 1 (`#4`–`#9`, Cutover):** Keep `2d6-pbta/v1` behavior 1:1. Do *not* add new TTRPG systems during
  cutover, but **do** eliminate package-global vocabulary reads in `internal/persona` (`#4`, `#6`), audit `on_deadline`
  rule preflight (`#7`), and run the `GOMODCACHE` parity checks (`#5`).
- **Milestone 3 (`#15`–`#16`, Party Buildcraft):** Treat `#15` (`design` track) as the **`semvocab/shacl` adoption
  gate** so abilities, stackable conditions, and delve resources compile from declarative shapes rather than growing a
  second hardcoded Go vocabulary. Open-SRD system packs (FitD, BRP, 5e-lite) stay parked until after `#16`.

---

## 3. Dynamic Adjudicator Schema Mapping (`BuildVerdictContract`)

The outer envelope of `submit_verdict` ([`internal/persona/schema.go`](../../internal/persona/schema.go)) and turn
identity injection ([`internal/persona/verdict.go`](../../internal/persona/verdict.go)) remain **engine-fixed**:
`{scalars, modifiers, bands, rationale}`, executor-injected `TurnID`/`ActionID`/`SceneID`, and `*bool` `requires_roll`.

At world boot, `BuildVerdictContract(compiledBundle, worldBoundsOverlay, mechanicSpec)` derives the interior:

| `submit_verdict` path | Source in `semvocab/shacl` + `MechanicSpec` | Schema & Executor / Applier Contract |
|---|---|---|
| `scalars.*` | `TurnVerdictShape` properties in `"verdict"` group (`sh:in`) + `requires_roll: bool` | Populates `scalars` enums; `Verdict.Triples()` projects these exact scalars onto the `turn` entity. |
| `modifiers` | `ModifierSource` (`sh:in`) + `MechanicSpec` reachability bounds ([`modifier.go`](../../internal/payload/modifier.go)) | Sets `source.enum`, `minimum`/`maximum`, `maxItems`, and reachability sum `[MinModifierTotal, MaxModifierTotal]`. |
| `bands.<band>` | `MechanicSpec.Bands()` (`auto` + roll bands) | Emits one `intentArraySchema` per band; executor checks `requires_roll` against declared band keys. |
| `set_attribute` | `effect-target` `PropertyShape`s: `xsd:integer`, `sh:maxCount 1`, `sh:minInclusive`/`sh:maxInclusive` | Populates `attribute.enum` via short alias; renders `[min..max]` + allowed subject `NodeShape`s in description. |
| `set_status` vs. `add/remove_condition` | `effect-target` `PropertyShape`s: `xsd:string`, `sh:in (...)` | `sh:maxCount 1` → single-valued `set_status`; unbounded `maxCount` → multi-valued `add_condition`/`remove_condition` using [`plan.go`](../../internal/effect/plan.go)'s set-reconcile fold. |
| `move_entity` & `*_relationship` | `effect-target` `PropertyShape`s: `EntityReferenceDatatype` + `sh:class` | `world.location.current` → `move_entity`; multi-valued refs → `relation.enum` with subject/target kind checks. |

### Four mandatory guardrails

1. **Flat JSON Schema (`Strict: false`, no nested `oneOf`):** Keep `bands` and `EffectIntent` flat objects; nested
   `oneOf` × bands × attributes causes provider 400s and degrades local GBNF decoders. `VerdictExecutor` enforces
   disjoint per-type fields and returns `ToolErrorInvalidArgs` for in-loop model self-correction.
2. **Explicit mutability allowlist (`effect-target` opt-in):** A SHACL `PropertyShape` is **read-only** to the
   Adjudicator unless mapped into an `effect-target` reconcile group and neither `RuleOpaque` nor `Protected`.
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
   - **Epistemic gate:** Scope every Lane 2 query by `world_ns` and audience eligibility *before* ranking so exact
     keyword hits never leak secret mystery truth or hidden clocks.

### Wall-clock `on_deadline` vs. World-clock thresholds (Issues `#3`, `#4`, `#7`, `#15`)

Per [`openspec/project.md`](../../openspec/project.md) ("World time is a world fact, governed by policy"):
- **Use `SemEngine` `on_deadline` / `cron` for:** operational stalled-turn recovery (`#3`), async turn-deadline
  warnings, and **scheduled-mode** ("living world") background faction/project clock ticks.
- **Never use wall-clock `on_deadline` for:** in-fiction durations (`1 round`, `10 rounds`, `until rest`) in
  **reactive** campaigns—otherwise buffs and conditions expire in real time while a solo creator reads narration,
  breaking zero-idle-cost and deterministic replay. Stamp `expires.at-tick` / phase predicates and clear via threshold
  rules when `campaign.clock` or `scene.phase` advances.

---

## 5. `GOMODCACHE` Pre-Migration Verification Checklist (`#5`, `#7`, `#15`)

Verify against pinned module source (`go doc` / `$(go env GOMODCACHE)`), filing upstream asks in `semengine` or
`semvocab` rather than hand-rolling local shims:

1. **Scoped registry parity (`#5`):** Confirm `processor/rule` (`RegisterWith`), `pkg/projection.ValidateContracts` /
   `NewMutationClient`, and `graph-ingest` all accept the same scoped `vocabulary` registry without touching a global
   map, and enforce the 3-segment lower-kebab predicate grammar.
2. **Projection contract cardinality (`#5`, `#15`):** Verify `<pack>.mapping.yaml` supports:
   - separate `BirthPredicates` vs. `ModeReconcile` `Groups` on the same entity kind (`CampaignBirth` vs.
     `CampaignState`, `TurnBirth` vs. `TurnState`),
   - **`1 NodeShape -> N Contracts`** when predicate sets overlap across stages (`TurnCompanionTrigger` vs.
     `TurnCompanionResult` in [`contracts_test.go`](../../internal/projectioncontract/contracts_test.go)), and
   - composition alongside boot-derived `mechanics-<pack>` contracts ([`internal/boot/rules.go`](../../internal/boot/rules.go)).
3. **Opacity, write-seam protection, & `on_deadline` preflight (`#5`, `#7`):**
   - Confirm `PackSpec` preserves `RuleOpaque: true` on prose and private mystery predicates while leaving `*.ref`
     pointers rule-matchable.
   - Confirm write-seam `Protected` predicates admit atomic world-seed `Create` and reject post-import mutations.
   - Update `bindSelectedMechanicsActions` and `definitionMutatesGraph` in
     [`internal/boot/rules.go`](../../internal/boot/rules.go) to walk `on_deadline` / `cron` action slices so package
     rules cannot bypass projection binding or capability caps inside deadline triggers.
4. **SHACL profile, short aliases, & world bound overlays (`#15`):** Confirm `semvocab/shacl` covers `minCount`,
   `maxCount`, `datatype` (`integer`, finite `float64`, byte-bounded `string`), `minInclusive`/`maxInclusive`,
   ordered `in`, and `class`/`EntityReferenceDatatype`; check short-alias support (`"health"` ↔
   `character.attribute.health`), per-world `[Min, Max]` narrowing overlays, and structured `Result` fields for
   `LineError` import diagnostics.
5. **Graph mutation recovery parity (`#5`):** Verify `ReconcileMutation` revision fencing (`KVRevision` CAS),
   `Triple.Context == Metadata.RequestID` rules, and the exact operational triples `SemEngine` `graph-ingest` injects
   on atomic create (`birthMatches` in [`internal/graphio/store.go`](../../internal/graphio/store.go)).
6. **Anti-drift & determinism gates (`#5`, `#6`, `#15`):** Replace AST-only scanning in
   [`closure_test.go`](../../internal/vocabulary/closure_test.go) with a bijection test between engine Go constants and
   the core `PackSpec`, plus a 100-iteration byte-identical `ToolDefinition` JSON test; keep versioned `MechanicSpec`
   and `RollGateMapping` functions in Go.

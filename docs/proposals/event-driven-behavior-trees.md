# Event-Driven Behavior Trees & Companion Gambits on `SemEngine`

**Status:** Architectural research brief and `/coordinate` design reference for Milestone 3 (`#15`–`#16`) and Stage 10
([`openspec/project.md`](../../openspec/project.md)). Authorizes no Milestone 1–2 scope expansion.

**Date:** 2026-12-07.

## 1. Thesis and Boundary

Behavior-tree architecture from autonomous-systems specifications (`BehaviorTree.CPP v4`, `W3C SCXML` mode supervision,
and ASL-style spec/binding separation) transfers cleanly to SemMachina's deterministic enemy tactics, companion
doctrine ("gambits"), and Stage 10 NPC Level-of-Detail (LOD) degradation—**provided continuous robotics tick machinery
and heavy physical-telemetry standards are stripped out at the door**.

Following [`AGENTS.md`](../../AGENTS.md) (`M1`–`M7`, Ponytail ladder) and
[`.agents/skills/orchestration-check/SKILL.md`](../../.agents/skills/orchestration-check/SKILL.md):

- **Adopt:**
  1. **Priority `fallback` + `sequence` decision trees over a typed Blackboard:** Express prioritized tactical choices
     declaratively in package data (`M7`) instead of encoding $N!$ negated guard permutations across flat `processor/rule`
     `on_enter` triggers.
  2. **Portable `Spec` vs. concrete `Binding` split:** Separate reusable behavior archetypes (`GambitSpec` with symbolic
     role slots `$self`, `$ally`, `$ward`, `$target`) from encounter/character bindings (`RoleBinding` to world entity
     IDs or deterministic selectors).
  3. **Outer lifecycle stances wrapping inner decision trees:** Let `semengine/pkg/lifecycle` own durable macro-stances
     (`patrolling`, `alerted`, `engaged`, `fleeing`, `yielded`) while each active stance selects one stateless inner
     `GambitSpec`.
- **Adapt:**
  - Replace $10\text{–}50\text{ Hz}$ `RUNNING` actuation loops with a **pure, synchronous, single-pass Decision BT**
    evaluated inside a caller-agnostic Go component (`~150 LOC` stdlib Go) only when a reactive turn or scheduled
    world-clock rule fires.
  - Reuse [`internal/scene/view.go`](../../internal/scene/view.go) (`*scene.View`: `Location`, deterministically
    ID-sorted `Members`, 1-hop `Neighbours`) directly as the **read-only Blackboard**, pre-filtered to the acting
    entity's epistemic view once Stage 8 lands.
- **Defer / Reject ("heavy standards later"):**
  - **No `tickRateHz` polling and no `RUNNING` cursor state in `ENTITY_STATES`:** Violates zero-idle-cost reactive
    pacing ([`openspec/project.md`](../../openspec/project.md)) and `orchestration-check` (*"Never store internal
    component state in `ENTITY_STATES`"*). Multi-turn actions record one domain fact (`npc.intent.active` or a progress
    clock segment) via `graph-ingest` and re-evaluate cleanly on the next turn trigger.
  - **No `onHalt` servo preemption or sustained telemetry `postcondition` windows:** SemMachina state mutations are
    atomic `pkg/projection` reconciliations fenced by `ExpectedRevision`, not physical actuators settling over streams.
  - **No `cel-go` expression engine initially:** Closed typed Go predicates validate statically at pack load with zero
    new dependencies (Ponytail step 4).
  - **No OGC SensorML 3.0, SWE Common 3.0, or OGC CS API schemas:** Physical-sensor units, CRS frames, and
    `/controlstreams` add parser weight with zero RPG caller today.

---

## 2. Minimal Single-Pass Gambit / BT Contract

A Gambit BT is a pure decision function, never a background goroutine or state-holding engine:

```text
Evaluate(view *scene.View, spec GambitSpec, binding RoleBinding, rng *dice.Source) (DecisionIntent, DecisionTrace, error)
```

### 2.1 Four Node Primitives (`~150 LOC` stdlib Go)

1. **`fallback` (Selector / priority OR):** Evaluates children in declared order; returns the first `Matched`
   `DecisionIntent` and records skipped higher-priority branches in `DecisionTrace`.
2. **`sequence` (Guarded step / short-circuit AND):** Evaluates child `condition` guards in order; aborts on the first
   `Unmatched` guard and emits the terminal `action` only when every guard passes.
3. **`condition` (Closed Blackboard predicate):** Pure read against `*scene.View` and resolved role entities (e.g.,
   `has_condition`, `resource_band`, `ally_threatened`, `ability_ready`, `clock_at_least`, `location_has_tag`). Never
   reads prose (`M1`), never reads `time.Now()`, and never mutates the graph.
4. **`action` (Closed intent emitter):** Emits a schema-validated `DecisionIntent` referencing registered vocabulary
   and `AbilitySpec` IDs (`use_ability`, `interpose`, `assist`, `reposition_tag`, `retreat`, `advance_clock`), never
   prose (`M2`, `M5`).

### 2.2 Portable Archetype (`GambitSpec`) vs. Encounter Binding (`RoleBinding`)

- **`GambitSpec` (mechanics / archetype pack data):** Declares ordered `fallback`/`sequence` nodes over symbolic role
  slots (`$self`, `$ward`, `$ally`, `$target`) and declared `AbilitySpec` / predicate IDs. Validated at package load
  against the active `semvocab/shacl` bundle ([`docs/proposals/semvocab-ruleset-packs.md`](semvocab-ruleset-packs.md))
  so unknown predicates, illegal condition enums, or missing abilities fail before play starts.
- **`RoleBinding` (world / character data):** Maps `$self` to the acting NPC or companion entity ID and binds `$ward` /
  `$target` either to an explicit entity ID or to a deterministic selector over `view.Members` (already sorted by
  entity ID in [`internal/scene/view.go:190-192`](../../internal/scene/view.go)). Any equal-priority tie-break consumes
  the recorded turn seed from `internal/dice` (`M4`), guaranteeing byte-identical replay.

### 2.3 Layer Placement (`orchestration-check`)

| Layer | Responsibility in Gambit Execution |
| --- | --- |
| **`processor/rule`** | Matches structural turn/window facts (e.g., `turn.phase == companion_window`) and triggers the evaluator component with a bounded cascade budget (`M5`). |
| **`semengine/pkg/lifecycle`** | Owns durable multi-turn NPC macro-stances (`patrolling` $\to$ `alerted` $\to$ `engaged` $\to$ `fleeing`) when state-machine recovery or multi-event transitions apply. |
| **Go Component** | Runs single-pass `Evaluate(...)` in memory over `*scene.View`, resolves the resulting `DecisionIntent` through the deterministic ability/effect resolver, and commits facts via `pkg/projection` (`ExpectedRevision`). |
| **Narrator Persona** | Reads the committed structured `DecisionIntent` + `ResolutionTrace` and voices the fiction (`M5` decision/voice split). |

---

## 3. Seam A — Milestone 3 Party Buildcraft & Micro-Delve (`#15`–`#16`)

In [`docs/proposals/magic-system-product-brief.md`](magic-system-product-brief.md) (Phase 2 deterministic resolver and
three-room micro-delve), Gambit BTs solve two concrete Milestone 3 problems without LLM spend (`M7`):

1. **Deterministic delve enemy tactics:** Micro-delve hazards and guardians express readable tactical priorities (e.g.,
   *disrupt channeling caster $\to$ press staggered target $\to$ guard chokepoint*) as versioned package data rather
   than hardcoded Go `switch` statements or combinatorial rule packs.
2. **Player-inspectable companion doctrine ("Gambit cards"):** Buildcraft extends naturally from equipping a companion's
   `AbilitySpec` loadout to ordering 3–5 priority gambit rows (*FFXII Gambit / Dragon Age Tactics* lineage). Because
   `Evaluate` returns a structured `DecisionTrace` naming which row matched (and why higher rows skipped), the UI
   resolution card can explain companion actions mechanically without prose guesswork.

---

## 4. Seam B — Stage 10 NPC Cognition & Admission-Gate LOD (`openspec/project.md`)

Stage 10 ([`openspec/project.md`](../../openspec/project.md)) and the capacity model in
[`docs/proposals/living-world-federation-roadmap.md`](living-world-federation-roadmap.md) (`Ambient` deterministic tier
vs. `4B` `Decision` tier, `rho_m <= 0.55` admission target, and *"Cognition proposes; authority commits"*) require
LLM-capable NPCs to degrade smoothly under inference or spend pressure.

A single outer `fallback` unifies both tiers behind one contract:

```text
stance("engaged") -> fallback(
  1. askDecisionPersona(tier="4B", budgetGate=admitted, maxIterations=1),
  2. tier0GambitSubtree("guard-engaged/v1")
)
```

- **Zero-stall degradation:** When the spend ledger or admission governor denies `askDecisionPersona` (`rho_m > 0.55`,
  hotspot crowding, campaign budget cap, or token-free `mockmodel` CI), branch `1` returns `Unmatched` immediately and
  branch `2` emits a valid, stance-appropriate `DecisionIntent` in `<1ms`.
- **Uniform downstream pipeline:** Both branches emit the **exact same `DecisionIntent` struct** (tagged with
  `provenance: persona | gambit`), validate against the same `ExpectedRevision` authority check before committing, and
  hand the same structured fact trace to the Narrator (`M2`, `M5`).

---

## 5. Deferred Capabilities & Revisit Triggers

| Deferred Pattern | Why Skipped Now | Revisit Trigger |
| --- | --- | --- |
| `RUNNING` ticks & `onHalt` preemption | Violates zero-idle-cost reactive pacing and `ENTITY_STATES` storage boundaries | Never for turn/clock RPG play; only if a real-time continuous simulation spin-off is ever scoped |
| `cel-go` guard expressions | Closed typed predicates cover delve tactics & gambits with zero new `go.mod` deps | Third-party pack authors demonstrate guard combinations that closed predicates cannot express cleanly |
| Hierarchical SCXML `catch` bubbling | `semengine/pkg/lifecycle` owns phase graphs; hand-rolling an FSM wrapper violates `M6` | Upstream ask to `semengine/pkg/lifecycle` only if flat phase recovery repeats transitions across >3 workflows |
| OGC SensorML / SWE Common / CS API | Robotics/sensor wire standards with no RPG caller | External physical-world or simulation gateway integration explicitly requires OGC CS API interop |

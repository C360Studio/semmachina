# SemEngine Foundation Docs and Persona-Seam ADR

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Persona runner ownership (ADR-001).** Recommended: SemMachina owns a narrow, audited
  bounded-persona runner and a world-scoped persona store directly on `SemEngine`, and borrows a
  `SemTeams` piece only when a per-piece audit shows it fits; legacy `SemStreams` agentic code is
  reference only, re-derived line by line. Alternative: adopt `SemTeams` as the persona runtime.
  This sets what issue #6 builds.
- **Entity IDs follow SemEngine ADR-102** (`org.platform.system.domain.type.instance`): positions
  1–2 are deployment authority from config, position 3 is the world namespace, 4–5 the entity's
  `domain.type`; template provenance moves onto the `campaign` entity. Existing worlds' IDs change
  at cutover (#5–#7), not in this docs change.
- **Timer guardrail.** `SemEngine` `on_deadline`/`cron` drive only operational timers (turn stalls,
  #3) and scheduled-mode world ticks; in-fiction durations fire off `campaign.clock` thresholds so
  reactive campaigns stay zero-idle-cost and replay deterministically.
- **No LLM community summaries at Tier 0/1.** Retrieval docs target `graph-lexical` BM25,
  ID-prefix `graph-clustering`, and Tier-1 `mergedSearch` RRF only.

## Why

The founding proposal, `openspec/project.md`, and four decision skills still target
`SemStreams beta.160`, broker-global `PERSONAS`, Epic B community summaries, and the legacy
`semdragon` ban. `SemEngine` deliberately omits the six `semstreams` agentic/persona packages
SemMachina imports (48 import sites across 17 non-test files in `internal/{boot,companion,
mockmodel,persona,stage,world}`). Issues #5–#9 need a written boundary before code moves.

## What Changes

- `docs/proposals/fiction-first-rpg.md`: append a dated `SemEngine` post-import section; earlier
  review text stays verbatim.
- `openspec/project.md`: `SemEngine` substrate list, ADR-102 ID layout, `org.platform` authority,
  `on_deadline` vs `campaign.clock` guardrail, Stage 10 LOD pointer to
  `docs/proposals/event-driven-behavior-trees.md`.
- `.agents/skills/{kv-or-stream,orchestration-check,new-payload,query-pattern}/SKILL.md`:
  retarget to `SemEngine` primitives.
- New `docs/adr/001-semengine-and-persona-boundary.md`: import inventory, ownership ruling,
  injected `VerdictContract` with canonical ordering, one `RegisterPack` vocabulary stack per
  world process.

## Track

`quick`: documents only; no spec Requirement, no `openspec/specs/` capability, no exported Go
surface, boot, or durability path changes; the repo has no `scripts/gate-files.sh`.

## Non-goals

- Any Go, `go.mod`, or test change; the import migration itself (#5–#9).
- Editing earlier dated review text in the founding proposal.

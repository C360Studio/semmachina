# SemEngine Foundation Docs and Persona-Seam ADR

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:b0e6986170fb

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Persona ownership (ADR-001).** SemMachina owns bounded persona execution and the world-scoped
  store on SemEngine. Reuse an individual SemTeams piece when it fits. Audit legacy SemStreams code
  line by line and re-derive any behavior selected for reuse. This sets what issue #6 builds.
- **Entity IDs follow SemEngine ADR-102** (`org.platform.system.domain.type.instance`). Document
  the transitional pin's ID convention and the ADR-102 target in both project.md and ADR-001.
  Specify deployment authority, world namespace, domain/type and campaign template provenance.
  Leave the persisted-ID migration strategy to the cutover work.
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
- `openspec/project.md`: `SemEngine` substrate list, transitional ID convention vs ADR-102 target, `org.platform` authority,
  `on_deadline` vs `campaign.clock` guardrail, Stage 10 LOD pointer to
  `docs/proposals/event-driven-behavior-trees.md`.
- `.agents/skills/{kv-or-stream,orchestration-check,new-payload,query-pattern}/SKILL.md`:
  retarget to `SemEngine` primitives.
- New `docs/adr/001-semengine-and-persona-boundary.md`: import inventory, ownership ruling,
  transitional ID convention vs ADR-102 target, injected `VerdictContract` with canonical ordering, one `RegisterPack` vocabulary stack per
  world process.

## Track

`quick`: documents only; no spec Requirement, no `openspec/specs/` capability, no exported Go
surface, boot, or durability path changes; the repo has no `scripts/gate-files.sh`.

## Non-goals

- Any Go, `go.mod`, or test change; the import migration itself (#5–#9).
- Editing earlier dated review text in the founding proposal.

## 1. Documents

- [x] 1.1 Write `docs/adr/001-semengine-and-persona-boundary.md` (inventory, ownership ruling,
  transitional pin ID convention vs ADR-102 target with deployment authority, world namespace,
  domain/type and campaign template provenance, injected `VerdictContract` with canonical
  ordering, per-process vocabulary stack) against `semengine@v0.1.0-alpha.11`
  and `semvocab@v0.2.2` in GOMODCACHE
- [x] 1.2 Update `openspec/project.md`: substrate list, transitional ID convention vs ADR-102
  target (same four elements as 1.1), `org.platform` authority,
  `on_deadline` vs `campaign.clock` guardrail, Stage 10 LOD pointer
- [x] 1.3 Append the dated `SemEngine` post-import section to `docs/proposals/fiction-first-rpg.md`
- [x] 1.4 Retarget the four decision skills to `SemEngine` primitives

## 2. Verify and Close

- [x] 2.1 `task spec:check` and `task ateam:doctor` pass; cross-read all seven files against
  `AGENTS.md` for consistency: `docs/proposals/fiction-first-rpg.md`, `openspec/project.md`,
  `docs/adr/001-semengine-and-persona-boundary.md`, and
  `.agents/skills/{kv-or-stream,orchestration-check,new-payload,query-pattern}/SKILL.md`
- [ ] 2.2 Archive this change after the approving review record

## 3. Review Round 1 (REQUEST CHANGES at 1515b01)

- [x] 3.1 `query-pattern` skill: GraphQL discovery reads the shipped `schema.graphql` (introspection
  `__schema`/`__type` is refused with HTTP 400; only `__typename` is served) and names the literal
  root fields `entity`, `entitiesByPrefix`, `entitiesByPredicate`, `pathSearch`
- [x] 3.2 Distinguish rule `deadline` (Go duration string) from `on_deadline` (action list fired once
  while the condition still holds) in `openspec/project.md`, the founding proposal, and the
  `kv-or-stream` and `orchestration-check` skills

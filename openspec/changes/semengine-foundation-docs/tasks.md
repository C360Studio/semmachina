## 1. Documents

- [ ] 1.1 Write `docs/adr/001-semengine-and-persona-boundary.md` (inventory, ownership ruling,
  transitional pin ID convention vs ADR-102 target with deployment authority, world namespace,
  domain/type and campaign template provenance, injected `VerdictContract` with canonical
  ordering, per-process vocabulary stack) against `semengine@v0.1.0-alpha.11`
  and `semvocab@v0.2.2` in GOMODCACHE
  - Hold: OPEN-Q proposal awaits owner approval
- [ ] 1.2 Update `openspec/project.md`: substrate list, transitional ID convention vs ADR-102
  target (same four elements as 1.1), `org.platform` authority,
  `on_deadline` vs `campaign.clock` guardrail, Stage 10 LOD pointer
- [ ] 1.3 Append the dated `SemEngine` post-import section to `docs/proposals/fiction-first-rpg.md`
- [ ] 1.4 Retarget the four decision skills to `SemEngine` primitives

## 2. Verify and Close

- [ ] 2.1 `task spec:check` and `task ateam:doctor` pass; cross-read all seven files against
  `AGENTS.md` for consistency: `docs/proposals/fiction-first-rpg.md`, `openspec/project.md`,
  `docs/adr/001-semengine-and-persona-boundary.md`, and
  `.agents/skills/{kv-or-stream,orchestration-check,new-payload,query-pattern}/SKILL.md`
- [ ] 2.2 Archive this change after the approving review record

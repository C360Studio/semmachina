# Tasks: Update Docs, Guides, OpenSpec Specs, and Cutover Runbook to SemEngine

## 1. Proposal Approval
- [ ] 1.1 Approve proposal, design, and spec deltas.
  - Hold: OPEN-Q proposal awaits owner approval

## 2. Update Active Docs, Guides, and Runbooks
- [ ] 2.1 Update `README.md` (`README.md:4,6,14,20-23,34,40`) to `SemEngine v0.1.0-alpha.15`, world-scoped `PERSONAS_<world_ns>`, and link `docs/runbooks/semengine-cutover.md` in place of the historical `beta.160` runbook. Acceptance: zero active `SemStreams` or `beta.160` runtime references remain in `README.md`.
- [ ] 2.2 Update `docs/guides/world-authoring.md` (`world-authoring.md:24,98-101,109-140,206-213`) and `docs/guides/testing.md` (`testing.md:108,119,145`) to ADR-102 6-part IDs (`org`/`platform`/`world_ns`), current `SemEngine` world-rule authority (`remove_triple`/`update_triple`/`reconcile_predicates`, no `add_triple`/`deny`/`cron`/`deadline`), world-scoped `PERSONAS_<world_ns>`, and `SemEngine` `natsclient` test harness terminology. Acceptance: guides match `openspec/specs/{world-loading,runtime-composition}/spec.md` with zero `SemStreams` references.
- [ ] 2.3 Update `docs/runbooks/creator-surface.md` (`creator-surface.md:4,21,180-186`) and `docs/runbooks/bellweather-gemini-smoke.md` (`bellweather-gemini-smoke.md:168`) to `SemEngine` strict GraphQL (`pathSearch` 499-neighbor bound, no `relationships`, `{subject,predicate,object}` triples, `extensions.damagedEntities`) and mark the 2026-08-12 `beta.160` smoke link as historical baseline evidence. Acceptance: zero active `SemStreams` or `beta.160` runtime references remain in either runbook.
- [ ] 2.4 Add `docs/runbooks/semengine-cutover.md` covering greenfield `SemEngine v0.1.0-alpha.15` / NATS `2.15.3` (`nats:2.15.3-alpine`) release pins, fresh-storage preflight, runtime/graph/surface contracts (`semengine_*` metrics, `PERSONAS_<world_ns>`, strict GraphQL), token-free validation (`task verify`, `task default`, `task smoke:surface:{isolation,preflight}`), teardown/re-provision recovery, and archive link to untouched `docs/runbooks/semstreams-beta160-migration.md`. Acceptance: runbook matches `go.mod`, `Taskfile.yml`, and `openspec/specs/runtime-composition/spec.md`.

## 3. Update OpenSpec Truth and In-Flight Hardening Design
- [ ] 3.1 Apply spec updates to `openspec/specs/{runtime-composition,world-graph-projection,place-ontology,player-session-surface,turn-sequencing,graph-projection-writes}/spec.md` (`runtime-composition:4,6-20`, `world-graph-projection:160-166`, `place-ontology:53`, `player-session-surface:59`, `turn-sequencing:109`, `graph-projection-writes:4`) while preserving every test-cited `### Requirement:` heading and keeping every requirement paragraph under 500 characters. Acceptance: `task spec:check` passes with zero warnings or errors.
- [ ] 3.2 Update `openspec/project.md` (`project.md:7-9,226-228,276-294`), `openspec/config.yaml` (`config.yaml:6-13`), and `openspec/changes/mystery-companion-hardening/design.md` (`design.md:5,52,58`) to reflect completed `SemEngine v0.1.0-alpha.15` cutover and ADR-102 6-part IDs while keeping `mystery-companion-hardening/tasks.md` hold annotations valid. Acceptance: `task spec:check` and `task spec:queue` pass cleanly.

## 4. Verify Full Gates and Audit Active References
- [ ] 4.1 Audit active docs and specs (`README.md`, `docs/guides/*`, `docs/runbooks/{bellweather-gemini-smoke,creator-surface,semengine-cutover}.md`, `openspec/specs/*`, `openspec/project.md`, `openspec/config.yaml`, `openspec/changes/mystery-companion-hardening/*`) for residual active `SemStreams`, `beta.160`, `2.14.4`, or `semstreams_` references, and confirm `docs/runbooks/semstreams-beta160-migration.md`, `openspec/changes/archive/**`, `docs/migration-evidence/*`, and `docs/smoke-results/*` are untouched. Acceptance: zero unexcused active references remain.
- [ ] 4.2 Run `task verify` and `task default`. Acceptance: both pass cleanly with zero skips or warnings.

## 5. Archive OpenSpec Change
- [ ] 5.1 After approving review record, archive `openspec/changes/semengine-docs-cutover-runbook/` to `openspec/changes/archive/<date>-semengine-docs-cutover-runbook/` in one docs-only commit with all tasks checked.

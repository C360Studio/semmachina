# Design: Update Docs, Guides, OpenSpec Specs, and Cutover Runbook to SemEngine

## Context

Verified in this session against `aafd5a47d2f0f9e6e3a627475415ea7f78e93ab1` (`go.mod:6` pins `github.com/c360studio/semengine v0.1.0-alpha.15`; `internal/testinfra/harness.go:57` and `cmd/bellweather-surface-stack/main.go:43` pin `nats:2.15.3-alpine`; `Taskfile.yml:24-43` defines `verify` and `default`, with `smoke:surface:isolation:run` inside `default` at `Taskfile.yml:30`):

- `README.md:4,6,14,20-23,34,40` cites `SemStreams v1.0.0-beta.160`, broker-global `PERSONAS`, and links `docs/runbooks/semstreams-beta160-migration.md` as the active cutover runbook.
- `docs/guides/world-authoring.md:24,98-101,109-140,206-213` still documents `org`+`world_ns` (omitting ADR-102 `platform`), `add_triple`/`deny` (refused/retired in `openspec/specs/world-loading/spec.md:44-64`), and broker-global `PERSONAS` (replaced by `PERSONAS_<world_ns>` in `openspec/specs/runtime-composition/spec.md:89-98`).
- `docs/guides/testing.md:108,119,145` cites `SemStreams` `natsclient` constructors.
- `docs/runbooks/creator-surface.md:4,21,180-186` cites `SemStreams` GraphQL, `beta.160` envelopes, and 999 relationships/place (now `SemEngine` `pathSearch` with 499 distinct neighbors/place and strict `{subject,predicate,object}` triples per `openspec/specs/world-graph-projection/spec.md:77-139`).
- `docs/runbooks/bellweather-gemini-smoke.md:168` links the historical `beta.160` smoke record without clarifying it is historical baseline evidence alongside the 2026-08-02 run.
- `docs/runbooks/semstreams-beta160-migration.md:1-234` is the historical `beta.160` / NATS `2.14.4` blue/green runbook referenced by archived migration evidence.
- `openspec/specs/`:
  - `runtime-composition/spec.md:4,6-20` has `Purpose: TBD` and `Beta.160 adoption uses isolated fresh storage` (zero `// spec:` citations).
  - `world-graph-projection/spec.md:108,157-172` has `Exhaustive map discovery follows bounded beta.160 pages` (cited 8x in `web/src/lib/server/world-projection.test.ts:250,444,623,650,676,756,861,1647`) and `Upstream query gaps remain explicit deployment gates` (`bounded beta.160 pagination`, `SemStreams issues #882–#886`).
  - `place-ontology/spec.md:53` (`SemStreams spatial indexing`), `player-session-surface/spec.md:59` (`SemStreams engine ask`), `turn-sequencing/spec.md:109` (`SemStreams issue #807`), `graph-projection-writes/spec.md:4` (`Purpose: TBD`).
- `openspec/changes/mystery-companion-hardening/{proposal.md:28,design.md:5,52,58,tasks.md:22}` still cites `SemStreams` release/tags or assigns persona-dispatch fencing to `SemEngine` rather than `SemMachina`'s persona layer (M6 / ADR-001).
- `openspec/project.md:7-9,226-228,276-294` and `openspec/config.yaml:6-13` still state transitional `SemStreams v1.0.0-beta.160` pin and transitional 6-part IDs.

## Goals / Non-Goals

- **Goals:** Align all active docs, guides, runbooks, and OpenSpec truth with `SemEngine v0.1.0-alpha.15` and NATS `2.15.3`; add greenfield `docs/runbooks/semengine-cutover.md`; pass `task verify` and `task default`.
- **Non-Goals:** Editing Go/TS code or tests, `AGENTS.md`, `.agents/**`, `docs/adr/*`, `docs/proposals/*`, archived `openspec/changes/archive/**`, `docs/migration-evidence/*`, `docs/smoke-results/*`, or running paid Gemini smokes.

## Decisions

### D1. Historical preservation, verbatim normative clauses, and `// spec:` heading stability
- **Option A (Recommended):** Update all active docs, `openspec/project.md`, `openspec/config.yaml`, `openspec/changes/mystery-companion-hardening/{proposal,design,tasks}.md`, and the 6 affected `openspec/specs/*` files to `SemEngine v0.1.0-alpha.15` and NATS `2.15.3`. Preserve 100% of canonical normative clauses and links across modified specs (moving detail into scenarios only where `ateam state spec-check`'s 500-char requirement-body cap requires it). Keep `docs/runbooks/semstreams-beta160-migration.md` untouched as historical archive. Preserve test-cited `### Requirement:` headings (`Exhaustive map discovery follows bounded beta.160 pages`, `Read surface composes SemEngine graph-query and strict graph-gateway without semstreams`); replace uncited `Beta.160 adoption uses isolated fresh storage` with `SemEngine adoption uses isolated fresh storage` scoped to initial greenfield deployment while preserving durable restarts against recorded storage. Keep persona-dispatch fencing ownership in `SemMachina` (`mystery-companion-hardening`, historical SemStreams `#807`).
  - *Cost:* Docs/OpenSpec edits only; zero test-citation churn. *Blast radius:* Listed docs and OpenSpec files. *Forecloses:* Renaming the cited `world-graph-projection` heading in this PR.
- **Option B:** Rename the cited `world-graph-projection` heading, edit `web/src/lib/server/world-projection.test.ts`, and delete `docs/runbooks/semstreams-beta160-migration.md`.
  - *Cost:* Mixes test-file edits into a docs issue and breaks archive cross-links. *Forecloses:* Strictly docs/spec-scoped PR and intact historical records.
- **Adopter seam:** Operators use `docs/runbooks/semengine-cutover.md`; `semstreams-beta160-migration.md` remains archive-only; existing `// spec:` citations remain green.

### D2. Greenfield `docs/runbooks/semengine-cutover.md` contract
- **Option A (Recommended):** Author `docs/runbooks/semengine-cutover.md` as a greenfield initial-deployment and verification runbook for `SemEngine v0.1.0-alpha.15` / NATS `2.15.3` (`nats:2.15.3-alpine`): release contract table, initial fresh-storage preflight (`go list -m`, zero `semstreams` audit, clean NATS `2.15.3` inspection, preserving unexpected state for investigation) plus ordinary restart against recorded storage, runtime/graph/surface contracts (`StepGraph`/`StepAgentic`/`StepRules`, `GRAPH_STATUS`, `PERSONAS_<world_ns>`, `semengine_*` metrics, strict GraphQL `pathSearch` 499-neighbor bound), token-free validation (`task verify`, `task default` which already runs `smoke:surface:isolation`, and separate action-free `task smoke:surface:preflight`), and pointer to historical `semstreams-beta160-migration.md`.
  - *Cost:* One focused greenfield deployment and verification runbook. *Blast radius:* `docs/runbooks/semengine-cutover.md` and `README.md` link. *Forecloses:* Documenting a non-existent `semstreams` blue/green bridge or prescribing re-provisioning for ordinary restarts.
- **Option B:** Clone `semstreams-beta160-migration.md` with blue/green rollback to a legacy `semstreams` stack.
  - *Cost:* Contradicts the recorded greenfield owner ruling. *Forecloses:* Accurate greenfield operations.
- **Adopter seam:** Operators verify fresh NATS `2.15.3` storage for initial deployment, preserve unexpected state if found, restart existing deployments against their own recorded storage, and run `task verify`, `task default`, and `task smoke:surface:preflight`.

### D3. Harness files and Go source comments out of scope
- **Option A (Recommended):** Leave `AGENTS.md`, `.agents/**`, `docs/adr/001-semengine-and-persona-boundary.md`, `docs/proposals/*`, and `internal/**/*.go` comments untouched in `#9`.
  - *Cost:* Zero harness-parity or Go-diff risk. *Blast radius:* Strictly `#9`'s listed doc/spec scope. *Forecloses:* Scrubbing Go comments or `.agents/` prose here.
- **Option B:** Scrub `AGENTS.md`, `.agents/**`, and `internal/**/*.go` comments in `#9`.
  - *Cost:* Touches 25+ Go files and harness parity files unrelated to operator docs. *Forecloses:* Clean docs/spec PR.
- **Adopter seam:** Active operator/authoring docs and OpenSpec truth reflect `SemEngine v0.1.0-alpha.15`; historical ADRs, proposals, and archived evidence remain intact.

## Risks / Trade-offs

- **`ateam state spec-check` 500-char requirement-body cap:** `spec-check` rejects any `### Requirement:` body exceeding 500 total chars before the first `#### Scenario:` (even with blank-line breaks). `player-session-surface` (2,521 chars) and `world-graph-projection` (606 chars) therefore keep concise requirement bodies while preserving 100% of canonical normative clauses and issue links verbatim in their scenarios.
- **`mystery-companion-hardening` holds:** Keep the OPEN-Q and BLOCKED holds in force. Update the dispatch hold to `Hold: BLOCKED awaits SemMachina persona-layer durable dispatch fencing (formerly SemStreams #807)` so `task spec:check` stays green.

## Migration Plan

1. After proposal approval, update `README.md`, `docs/guides/{world-authoring,testing}.md`, `docs/runbooks/{bellweather-gemini-smoke,creator-surface}.md`, and add `docs/runbooks/semengine-cutover.md`.
2. Apply OpenSpec updates to `openspec/specs/*`, `openspec/project.md`, `openspec/config.yaml`, and `openspec/changes/mystery-companion-hardening/{proposal,design,tasks}.md`.
3. Audit active docs/specs for residual `SemStreams`/`beta.160`/`2.14.4` runtime references, run `task verify` and `task default`, and archive after review approval.

## Open Questions

- None beyond D1–D3 above (`v0.1.0-alpha.15` pin `#8#issuecomment-7552067674` and greenfield zero-`semstreams` rulings already on record).

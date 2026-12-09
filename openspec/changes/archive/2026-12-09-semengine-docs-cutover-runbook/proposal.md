# Update Docs, Guides, OpenSpec Specs, and Cutover Runbook to SemEngine

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:8b36e954c50c

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Keep historical migration records and test-cited requirement headings intact while updating all active docs and specs.** Triggered because archived evidence and eight automated frontend tests depend on existing historical files and exact heading titles. Active guides, runbooks, and specs move to the current substrate and broker version, the old migration runbook stays archived for traceability, and no test files need editing; choosing the alternative expands this documentation change into test edits and breaks archived links.
- **Author the new cutover runbook as a greenfield deployment and verification guide rather than a legacy rollback playbook.** Triggered because no legacy runtime worlds or bridges exist under the recorded milestone rulings. Operators get a clean fresh-storage preflight, runtime contract, and verification checklist for the current substrate and broker version instead of a fictional rollback procedure to an absent legacy stack.
- **Keep agent harness instructions, architectural decision records, proposals, and Go code comments out of this change.** Triggered because those files are historical rationale, harness parity checks, or source comments outside the issue's active documentation scope. Limiting edits to operator docs, guides, runbooks, and specifications keeps the change focused and avoids unrelated code or harness churn.

## Why

After PRs #17–#23 completed the Go and web cutover to `SemEngine v0.1.0-alpha.15` and NATS `2.15.3`, active documentation (`README.md`, `docs/guides/{world-authoring,testing}.md`, `docs/runbooks/{bellweather-gemini-smoke,creator-surface}.md`), current `openspec/specs/*`, `openspec/project.md`, `openspec/config.yaml`, and `openspec/changes/mystery-companion-hardening/design.md` still cite `SemStreams v1.0.0-beta.160`, NATS `2.14.4`, broker-global `PERSONAS`, and retired rule/GraphQL shapes. Issue #9 aligns all active docs and specs with `SemEngine` and adds `docs/runbooks/semengine-cutover.md`.

## What Changes

- Update `README.md`, `docs/guides/world-authoring.md`, `docs/guides/testing.md`, `docs/runbooks/bellweather-gemini-smoke.md`, and `docs/runbooks/creator-surface.md` to `SemEngine v0.1.0-alpha.15`, NATS `2.15.3`, ADR-102 6-part IDs, world-scoped `PERSONAS_<world_ns>`, and strict `graph-gateway` contracts.
- Add `docs/runbooks/semengine-cutover.md` for greenfield `SemEngine` deployment and verification, preserving `docs/runbooks/semstreams-beta160-migration.md` and archived evidence untouched.
- Update `openspec/specs/{runtime-composition,world-graph-projection,place-ontology,player-session-surface,turn-sequencing,graph-projection-writes}/spec.md`, `openspec/project.md`, `openspec/config.yaml`, and `openspec/changes/mystery-companion-hardening/design.md` while keeping all cited requirement headings and `Hold:` lines valid.

## Track

`design`: modifies Requirements across five capabilities under `openspec/specs/` (`runtime-composition`, `world-graph-projection`, `place-ontology`, `player-session-surface`, `turn-sequencing`).

## Non-goals

- Game-repo documentation and OpenSpec alignment only; no `SemEngine` upstream ask is required.
- Modifying Go/TypeScript source, `AGENTS.md`, `.agents/**`, `docs/adr/*`, `docs/proposals/*`, `openspec/changes/archive/**`, `docs/migration-evidence/*`, or `docs/smoke-results/*`.
- Authorizing or running paid Gemini smokes.

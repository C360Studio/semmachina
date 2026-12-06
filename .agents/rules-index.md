# Rules Enforcement Index

## 1. SemMachina game and substrate boundaries

| Gate | Rule | Enforcement & Test |
| --- | --- | --- |
| `review` | M1 Fiction boundary: only agentic personas read fiction; rules and components never parse, regex, or branch on prose | `.agents/contracts/semmachina-reviewer.md` |
| `verify+review` | M2 Closed exit vocabulary: every persona exits through schema-validated terminal tools emitting structured triples from a closed, registered vocabulary | `internal/persona` tests; review |
| `verify+review` | M3 Facts vs requests: world facts live in KV/`ENTITY_STATES` (`graph-ingest` sole writer, no TTL eviction), player actions on JetStream streams, and prose in `ObjectStore` via ref-triples | `internal/ledger/purity_test.go`; integration tests; review |
| `verify+review` | M4 Seeded determinism: all dice/resolution randomness is seeded with recorded seeds so replay and the writer loop reproduce byte-identically | `internal/dice` tests; review |
| `verify+review` | M5 Bounded cognition & decision/voice split: every persona/rule chain carries iteration caps with explicit cap-exhaustion handling, capped NPC cascades, and structured-only NPC decisions voiced by the narrator | `internal/stage` & `internal/persona` tests; review |
| `review` | M6 Substrate & agentic discipline: Tier 0/1 substrate belongs to `SemEngine` (file upstream asks, never hand-roll); `SemEngine` stays free of agentic runtime; `SemMachina` owns or selectively borrows from `SemTeams` for bounded persona execution, and any `SemStreams` reference code requires close audit before porting | `.agents/contracts/semmachina-reviewer.md` |
| `verify+review` | M7 Attributable spend & worlds-as-data: every LLM call is an evented, attributable message (token-free default CI via `mockmodel`); worlds, rules, and personas load from immutable versioned packages, never hardcoded in Go | `internal/testinfra` (`TestSuite_NamesNoRemoteEndpoint`); `internal/world` tests; review |

## 2. Ponytail decision ladder and code discipline

| Gate | Rule | Enforcement & Test |
| --- | --- | --- |
| `verify+review` | Follow the 6-step Ponytail decision ladder; no unrequested abstractions, wrappers, or dependencies | `scripts/ateam hook` |
| `verify+review` | Every intentional deferral uses `// shortcut: <the limit>, <when to upgrade>`, scanned by `ateam state debt` | `scripts/ateam state debt` |
| `verify+review` | Non-trivial logic ships with a test using an independent oracle and proven able to fail via non-destructive mutation check (`task mutate:check` or `cp` + SHA-256; never `git checkout`/`restore`/`stash`/`reset`), reporting `detection`, `survivor`, `invalid`, or `inconclusive` | `task mutate:check`; review |
| `verify+review` | Changes with interacting inputs, stated laws (round-trip, idempotence), or order-dependent histories record whether generated checks (fuzz or property tests) are used or why examples suffice, prove boundary reach and assertion activation, and check histories against a reference model | `task test:unit`; review |
| `verify+review` | New or modified Go Test/Fuzz/Example and Vitest tests carry attached spec references (`// spec:` or `//aip:verifies`); syntactic attribution does not prove semantic coverage | `scripts/ateam test-spec`; review |
| `verify` | Source passes Go and frontend formatters, vet, strict type checks, pinned `revive`, zero-skip, and test-tier gates with zero warnings | `task lint` |
| `review` | Task conclusions and handoffs end with 1–2 lines stating what was skipped/not checked and any residual risk; acknowledgements and progress updates need no footer but still name blockers, failed or unavailable checks, and changed risks | review |

## 3. Hooks, MCP budget, and multi-agent parity

| Gate | Rule | Enforcement & Test |
| --- | --- | --- |
| `verify` | `AGENTS.md` stays under 24,000 bytes, `CLAUDE.md` only imports `@AGENTS.md`, and rule row counts match `.agents/rules-index.md` | `task ateam:doctor` |
| `verify` | Canonical skills in `.agents/skills/*/SKILL.md` have matching thin adapters in `.claude/skills/` and `.gemini/commands/` | `task ateam:doctor` |
| `verify` | Hook configs in `.claude/settings.json`, `.codex/hooks.json`, `.gemini/settings.json`, and `.agents/hooks.json` map native events to `scripts/ateam hook` | `task ateam:doctor` |
| `verify` | `ateam mcp` exposes only the 2 multiplexed tools (`ateam_state`, `ateam_task`) with `<300` total schema tokens | `task ateam:doctor` |
| `verify` | `ateam hook` executes normalized lifecycle events in `<10ms` target budget (`doctor` warns `>10ms`, fails `--check` `>100ms`) with zero external runtime dependencies | `task ateam:doctor` |

## 4. State, OpenSpec, Forge (GitHub/Gitea), and Definition of Done

| Gate | Rule | Enforcement & Test |
| --- | --- | --- |
| `review` | Clarify Deliverable, Scope/non-goals, Definition of Done, and Stop boundary before mutating state | `.agents/protocol.md` |
| `verify+review` | Shared state syncs with GitHub (`gh`/API) or Gitea (`tea`/API v1) and git worktrees, cached in gitignored `.ateam/state.json` | `scripts/ateam state pickup` |
| `verify+review` | Team settings (`ateam_version`, `ateam_command`) live in `.agents/ateam.json` (validated by `ateam doctor --check`), while review/merge policy stays in `.agents/review-policy.json` and `.ateam/` is runtime cache only | `task ateam:doctor` |
| `verify` | OpenSpec changes/specs validate strictly via `task spec:check`, and `Hold:` / caveats (`HALT`, `RED`, `BLOCKED`, `WONTDO`, `OPEN-Q`) are parsed by `task spec:queue` | `task spec:check` |
| `review` | Non-trivial work's OpenSpec `proposal.md` stays one page (≤ 60 lines), lists owner decisions in plain words under `## Decisions you are making by approving` (`spec:check` fails its absence once `design.md` exists), and carries `Approved-by:` bound to `spec:queue`'s SHA-256 digest while Task 1 holds `Hold: OPEN-Q proposal awaits owner approval` | `task spec:check`; review |
| `review` | A non-trivial change declares `quick` or `design` at Clarify; `design` is required when adding a spec Requirement, touching multiple capabilities under `openspec/specs/`, adding adopter-reachable exported surface, or touching boot (`internal/boot/`), durability/ack/resume behavior, or a gate file (`design.md` ≤ 120 lines via `/design`) | `task spec:check`; review |
| `verify` | `ateam bench --selftest` verifies good/bad reference fixtures and mutation detection before any live benchmark run | `scripts/ateam bench --selftest` |
| `verify` | `task verify` runs `ateam:doctor`, `lint`, `build`, `spec:check`, `test:unit`, and `frontend:test` on a clean tree, and real-infrastructure changes also pass the relevant Docker test lanes (`task default`) | `task verify`; CI |
| `verify+review` | Review requires an independent reviewer (`semmachina-reviewer` + `.agents/contracts/reviewer.md`) not weaker than every implementer by model tier then effort band, with cross-provider separation per `.agents/review-policy.json` | `task merge:check`; review |
| `merge:check+review` | Non-draft code PRs carry `implemented-by:` and `reviewed-by:` lines (agent, model, effort) and a commit-bound PR review record comment (`Reviewed at <sha>`), checked alongside `main` ruleset and open `class:flake` issues by `task merge:check` | `task merge:check` |
| `review` | A PR archives its completed OpenSpec change in a document-only commit after its approving review record and before auto-merge is armed; once merged, the claiming agent prunes its worktree and remote branch (`ateam state prune`) | `.agents/protocol.md` § Close; `scripts/ateam state pickup` |

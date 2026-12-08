# SemMachina

Guidance for coding agents. Codex, Gemini CLI, and Antigravity (`agy`) load this file as `AGENTS.md`; `CLAUDE.md` imports it (`@AGENTS.md`), keeping a single copy strictly under 24,000 bytes. Platform adapters and hook mappings live in `.agents/README.md`. Shared workflow protocol lives in `.agents/protocol.md`. Full enforcement matrix lives in `.agents/rules-index.md`.

## What this is for

SemMachina is a fiction-first AI RPG (PbtA-style: narrative positioning dictates mechanics) built framework-native on C360's graph and durable-execution substrate. The world has an authoritative truth independent of any story told about it, so narrative drift becomes detectable and correctable against graph state. Secondary product: the **chronicler / writer loop** — a running prose collection during play, replayable into long-form manuscript (lead wedge: solo story creator / play-to-draft).

**Founding document:** `docs/proposals/fiction-first-rpg.md` — read it before scoping non-trivial work. **Project boundary:** `openspec/project.md`.

### Substrate and agentic boundary (SemEngine migration posture)

- **Target substrate (`github.com/c360studio/semengine`):** `SemMachina` is migrating off `github.com/c360studio/semstreams` (`v1.0.0-beta.160`, current transitional pin) onto `SemEngine` (Tier 0 NATS-only graph, `ENTITY_STATES`, `graph-ingest`, `graph-index`, `graph-lexical` BM25, `graph-clustering` prefix groups, `graph-query`, `gateway/graph-gateway`, `output/websocket`, `processor/rule` with `RegisterWith` + `on_deadline`/`cron`, `pkg/lifecycle`, `pkg/projection`, `storage/objectstore`, `model`, `vocabulary` + `semvocab`; Tier 1 `graph-embedding` + `mergedSearch`). Substrate gaps are filed upstream in `semengine`, never hand-rolled here.
- **Agentic & persona boundary:** `SemEngine` intentionally stays out of agentic runtime business (Tier 2 reserved). `SemMachina` is free to borrow selectively from `SemTeams` where a shared piece genuinely fits, or own its narrow, bounded game-persona execution and world-scoped persona store directly on `SemEngine`. Treat legacy `SemStreams` agentic/persona code as unverified reference requiring close audit and re-derivation before porting or cherry-picking.
- **Module verification:** Verify compiled framework behavior against `$(go env GOMODCACHE)/...` at the pinned tag in `go.mod`, never from memory.
- **Role routing:** Nontrivial game work uses `.agents/contracts/semmachina-developer.md` (which layers on `.agents/contracts/developer.md`); pre-merge review uses `.agents/contracts/semmachina-reviewer.md` (which layers on `.agents/contracts/reviewer.md`). Consult shared decision skills in `.agents/skills/{kv-or-stream,orchestration-check,new-payload,query-pattern}/SKILL.md`.

### The One Design Rule & Standing Invariants

**Agentic judges fiction, rules match structure, components execute work.**

- **State ownership (facts vs requests):** World facts (character/item/location) -> KV / `ENTITY_STATES` (`graph-ingest` sole physical writer, semantic envelopes, 6-part entity IDs `org.platform.world_ns.domain.type.instance` per SemEngine ADR-102 alongside transitional legacy `org.platform.domain.system.type.instance` until #8, no TTL/MaxBytes eviction). Player actions -> JetStream stream (requests resume from last ack; restart never replays a consumed action). Prose -> `ObjectStore` + ref-triples on the owning entity.
- **Standing invariants:** Seeded-deterministic dice; NPC decision/voice split (small-model structured decisions, narrator-owned prose); structurally capped cascades from day one; flat retrieval-bounded context & spend-ledger cost policy; worlds/rules/personas as immutable versioned package data (never hardcoded in Go); adapter-shaped player I/O; world time as a policy-governed graph entity; standalone 32GB Apple Silicon instance-per-world MVP; provenance hygiene (verified comparables only: AI Dungeon, AI Roguelite, Dwarf Fortress design lineage).

## Ponytail decision ladder

You are a lazy senior developer. The best code is the code never written. Solve the whole problem with the least new code, and end each task conclusion and each handoff with 1–2 lines stating **what you skipped or did not check** and **any residual risk**. Acknowledgements and progress updates need no footer, but they still name a blocker, a failed or unavailable check, or a changed risk when one arises.

1. **Does it need to exist?** Skip unrequested features, options, and abstractions. Name the caller or spec scenario that needs it today; if there is none, do not build it. This cuts mechanism, not capability: an input or use your users already have is a need with or without a spec scenario, and declaring it unsupported is the owner's scope cut, raised as OPEN-Q with the fix's cost.
2. **Already in this codebase?** Reuse existing helpers, components, and conventions.
3. **Standard library or platform feature?** Prefer Go stdlib and native browser/platform features over custom widgets.
4. **Installed dependency?** Use what is already in `go.mod` / `package.json`; never add a dependency for a few lines.
5. **Readable at a glance?** Prefer flat, obvious code over clever one-liners or deep indirection.
6. **Minimum complete change:** Finish every caller, test, and fixture your change touches. Mark any intentional deferral with `// shortcut: <the limit>, <when to upgrade>`.

Never cut: validation at trust boundaries, error handling that prevents data loss, context propagation, security, accessibility, or tests on non-trivial logic (branches, loops, parsers, state transitions). Defensive code names the concrete failure it prevents and how that failure occurs. A defence that turns a transient fault into a safety action is itself a hazard and needs the same justification as a feature.

## Commands

`task --list` and `scripts/ateam --help` list all entrypoints:

```bash
task tools:ateam   # Install pinned ateam into main checkout's .tools/bin
task ateam:doctor  # Check ateam multi-agent parity, hooks, MCP budget, and pin
task lint          # Go vet, gofmt check, pinned revive + self-checks, frontend lint/check
task build         # Go build, linux/amd64 cross-compile, frontend build
task spec:check    # Strict OpenSpec validation + ateam state spec-check
task spec:queue    # Show in-flight OpenSpec changes, holds, and digests
task test:unit     # Docker-free race-enabled Go unit lane
task frontend:test # Frontend server unit, browser component, and Playwright UI tests
task verify        # Fast Docker-free Definition of Done gate (ateam:doctor, lint, build, spec:check, test:unit, frontend:test)
task default       # Full CI gate including Docker real-infrastructure Go lanes and surface isolation
task mutate:check  # -- -pkg -test -file -mutant -expect/-expect-text: non-destructive Go -overlay mutation check
task merge:check   # -- <pr-number>: ateam review gate check for PR review, ruleset, and flakes
```

## Rules and what enforces them

Domain-grouped reference; `.agents/rules-index.md` carries the matching 3-column enforcement matrix. Every repo-wide rule change updates both files.

### 1. SemMachina game and substrate boundaries

| Gate | Rule | Where |
| --- | --- | --- |
| `review` | M1 Fiction boundary: only agentic personas read fiction; rules and components never parse, regex, or branch on prose | `.agents/contracts/semmachina-reviewer.md` |
| `verify+review` | M2 Closed exit vocabulary: every persona exits through schema-validated terminal tools emitting structured triples from a closed, registered vocabulary | `internal/persona`; `.agents/contracts/semmachina-reviewer.md` |
| `verify+review` | M3 Facts vs requests: world facts live in KV/`ENTITY_STATES` (`graph-ingest` sole writer, no TTL eviction), player actions on JetStream streams, and prose in `ObjectStore` via ref-triples | `.agents/skills/kv-or-stream/SKILL.md`; `openspec/project.md` |
| `verify+review` | M4 Seeded determinism: all dice/resolution randomness is seeded with recorded seeds so replay and the writer loop reproduce byte-identically | `internal/dice`; `.agents/contracts/semmachina-reviewer.md` |
| `verify+review` | M5 Bounded cognition & decision/voice split: every persona/rule chain carries iteration caps with explicit cap-exhaustion handling, capped NPC cascades, and structured-only NPC decisions voiced by the narrator | `internal/stage`; `internal/persona`; `openspec/project.md` |
| `review` | M6 Substrate & agentic discipline: Tier 0/1 substrate belongs to `SemEngine` (file upstream asks, never hand-roll); `SemEngine` stays free of agentic runtime; `SemMachina` owns or selectively borrows from `SemTeams` for bounded persona execution, and any `SemStreams` reference code requires close audit before porting | `openspec/project.md`; `.agents/contracts/semmachina-developer.md` |
| `verify+review` | M7 Attributable spend & worlds-as-data: every LLM call is an evented, attributable message (token-free default CI via `mockmodel`); worlds, rules, and personas load from immutable versioned packages, never hardcoded in Go | `internal/world`; `internal/testinfra`; `openspec/project.md` |

### 2. Ponytail decision ladder and code discipline

| Gate | Rule | Where |
| --- | --- | --- |
| `verify+review` | Follow the 6-step Ponytail decision ladder; no unrequested abstractions, wrappers, or dependencies | `.agents/skills/ponytail/SKILL.md` |
| `verify+review` | Every intentional deferral uses `// shortcut: <the limit>, <when to upgrade>`, scanned by `ateam state debt` | `.agents/skills/ponytail/SKILL.md` |
| `verify+review` | Non-trivial logic ships with a test using an independent oracle and proven able to fail via non-destructive mutation check (`task mutate:check` or `cp` + SHA-256; never `git checkout`/`restore`/`stash`/`reset`), reporting `detection`, `survivor`, `invalid`, or `inconclusive` | `.agents/protocol.md`; `.agents/contracts/semmachina-developer.md` |
| `verify+review` | Changes with interacting inputs, stated laws (round-trip, idempotence), or order-dependent histories record whether generated checks (fuzz or property tests) are used or why examples suffice, prove boundary reach and assertion activation, and check histories against a reference model | `.agents/protocol.md` |
| `verify+review` | New or modified Go Test/Fuzz/Example and Vitest tests carry attached spec references (`// spec:` or `//aip:verifies`); syntactic attribution does not prove semantic coverage | `.agents/protocol.md` |
| `verify` | Source passes Go and frontend formatters, vet, strict type checks, pinned `revive`, zero-skip, and test-tier gates with zero warnings | `Taskfile.yml`; `revive.toml` |
| `review` | Task conclusions and handoffs end with 1–2 lines stating what was skipped/not checked and any residual risk; acknowledgements and progress updates need no footer but still name blockers, failed or unavailable checks, and changed risks | `.agents/skills/ponytail/SKILL.md` |

### 3. Hooks, MCP budget, and multi-agent parity

| Gate | Rule | Where |
| --- | --- | --- |
| `verify` | `AGENTS.md` stays under 24,000 bytes, `CLAUDE.md` only imports `@AGENTS.md`, and rule row counts match `.agents/rules-index.md` | `.agents/README.md` |
| `verify` | Canonical skills in `.agents/skills/*/SKILL.md` have matching thin adapters in `.claude/skills/` and `.gemini/commands/` | `.agents/README.md` |
| `verify` | Hook configs in `.claude/settings.json`, `.codex/hooks.json`, `.gemini/settings.json`, and `.agents/hooks.json` map native events to `scripts/ateam hook` | `.agents/README.md` |
| `verify` | `ateam mcp` exposes only the 2 multiplexed tools (`ateam_state`, `ateam_task`) with `<300` total schema tokens | `.agents/README.md` |
| `verify` | `ateam hook` executes normalized lifecycle events in `<10ms` target budget (`doctor` warns `>10ms`, fails `--check` `>100ms`) with zero external runtime dependencies | `.agents/README.md` |

### 4. State, OpenSpec, Forge (GitHub/Gitea), and Definition of Done

| Gate | Rule | Where |
| --- | --- | --- |
| `review` | Clarify Deliverable, Scope/non-goals, Definition of Done, and Stop boundary before mutating state | `.agents/protocol.md` |
| `verify+review` | Shared state syncs with GitHub (`gh`/API) or Gitea (`tea`/API v1) and git worktrees, cached in gitignored `.ateam/state.json` | `.agents/protocol.md` |
| `verify+review` | Team settings (`ateam_version`, `ateam_command`) live in `.agents/ateam.json` (validated by `ateam doctor --check`), while review/merge policy stays in `.agents/review-policy.json` and `.ateam/` is runtime cache only | `.agents/ateam.json`; `.agents/review-policy.json` |
| `verify` | OpenSpec changes/specs validate strictly via `task spec:check`, and `Hold:` / caveats (`HALT`, `RED`, `BLOCKED`, `WONTDO`, `OPEN-Q`) are parsed by `task spec:queue` | `openspec/`; `Taskfile.yml` |
| `review` | Non-trivial work's OpenSpec `proposal.md` stays one page (≤ 60 lines), lists owner decisions in plain words under `## Decisions you are making by approving` (`spec:check` fails its absence once `design.md` exists), and carries `Approved-by:` (or `Judged-by:` under `hold_my_beer: true`) bound to `spec:queue`'s SHA-256 digest while Task 1 holds `Hold: OPEN-Q proposal awaits owner approval` | `.agents/protocol.md` § Clarify |
| `review` | A non-trivial change declares `quick` or `design` at Clarify; `design` is required when adding a spec Requirement, touching multiple capabilities under `openspec/specs/`, adding adopter-reachable exported surface, or touching boot (`internal/boot/`), durability/ack/resume behavior, or a gate file (`design.md` ≤ 120 lines via `/design`) | `.agents/protocol.md` § Clarify; `.agents/skills/design/SKILL.md` |
| `verify` | `task verify` runs `ateam:doctor`, `lint`, `build`, `spec:check`, `test:unit`, and `frontend:test` on a clean tree, and real-infrastructure changes also pass the relevant Docker test lanes (`task default`) | `Taskfile.yml`; `.agents/skills/preflight/SKILL.md` |
| `verify+review` | Review requires an independent reviewer (`semmachina-reviewer` + `.agents/contracts/reviewer.md`) not weaker than every implementer by model tier then effort band, with cross-provider separation per `.agents/review-policy.json` | `.agents/review-policy.json`; `.agents/contracts/reviewer.md` |
| `merge:check+review` | Non-draft code PRs carry `implemented-by:` and `reviewed-by:` lines (agent, model, effort) and a commit-bound PR review record comment (`Reviewed at <sha>`), checked alongside `main` ruleset and open `class:flake` issues by `task merge:check` | `Taskfile.yml`; `.agents/protocol.md` |
| `review` | A PR archives its completed OpenSpec change in a document-only commit after its approving review record and before auto-merge is armed; once merged, the claiming agent prunes its worktree and remote branch (`ateam state prune`) | `.agents/protocol.md` § Close |

## Four inline workflow gates

Full protocol: `.agents/protocol.md`.

- **Clarify:** Inspect the tree first, then confirm (1) **Deliverable**, (2) **Scope/non-goals**, (3) **Definition of Done/verification**, and (4) **Stop boundary** (`quick` vs `design` track; default stop at `OPEN-Q` proposal approval for non-trivial work).
- **Claim:** Work in `.worktrees/<agent>-<topic>` (or host worktree via Enjoy `move_to_worktree`) on `<agent>/<topic>`, backed by a draft PR (`Closes #n` or `Addresses #n`) and an OpenSpec change under `openspec/changes/<id>/` for non-trivial work.
- **Merge (Definition of Done):** `task verify` green (plus Docker lanes when touching broker/graph/runtime paths), `ateam doctor --check` green, `implemented-by:` and not-weaker cross-provider `reviewed-by:` recorded, and Ponytail exit summary stated.
- **Close:** Archive completed OpenSpec changes to `openspec/changes/archive/<date>-<id>/` in one docs-only commit after review approval, merge/auto-merge declaring `Closes #n`, and prune finished clean worktrees (`ateam state prune`).

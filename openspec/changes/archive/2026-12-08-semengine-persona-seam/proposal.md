# Replace SemStreams Agentic and Persona Packages per ADR-001

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:afd2d92b7da9

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **In-process bounded persona runner on the task queue.** Triggered because the new engine substrate omits all agentic runtime packages. Each world process runs one narrow in-process persona loop that consumes queued persona tasks, calls configured model endpoints directly, dispatches terminal tools locally with injected turn identity, emits an attributable spend event for every model call, and publishes a structured failure event before acknowledging any unrecoverable or budget-exhausted task, removing two intermediate broker hops and legacy bridge components.
- **World-scoped persona fragment store with fresh-start posture.** Triggered because persona voice fragments must be isolated per world instance rather than shared globally across a broker. Each world seeds and reads its own isolated persona store on startup, with no migration or fallback reads from legacy global persona storage under the greenfield ruling.
- **Injected verdict contract with deterministic tool schemas.** Triggered because the adjudicator's closed-vocabulary schema and validator must agree by construction and never drift or churn prompt-prefix caches across restarts. The composition root constructs one canonically sorted verdict contract at startup and passes it to both the tool schema builder and the verdict validator, eliminating global vocabulary reads inside the persona layer.
- **Native engine envelopes for persona tasks, failures, and spend events.** Triggered because retiring the legacy agentic loop lets every persona task, loop-failure event, and model-call spend record use the new engine message envelope and payload registry directly, removing temporary legacy message shims from stage and payload packages.

## Why

`internal/{mockmodel,persona,companion,stage,world,boot}` still import the six legacy `semstreams` agentic and persona packages (`agentic`, `persona`, `model/wire`, `processor/agentic-{loop,model,tools}`) that `SemEngine` deliberately excludes from Tier 0/1 (ADR-001). Issue #6 replaces all six with SemMachina's owned bounded persona runner, world-scoped persona store, shared OpenAI wire types, and injected `VerdictContract` (`2d6-pbta/v1`) so issue #7 can finish migrating rules, lifecycle, and boot composition to `SemEngine`.

## What Changes

- Add shared OpenAI chat-completions wire types (`internal/modelwire`) used by both the owned persona runner and `internal/mockmodel`, removing `semstreams/model/wire` and migrating `mockmodel` and `boot.Config.Models` to `semengine/model`.
- Define `TaskMessage`, `LoopFailedEvent`, `ModelCallEvent`, and tool definition/choice wire types in `internal/payload` registered in `payload.RegisterPayloads`, and remove retired `semstreams/agentic` registration from `RegisterLegacyPayloads`.
- Own bounded persona execution (`internal/persona`): in-process `ToolRegistry`, `Runner` consuming `agent.task.*` on `AGENT` via `semengine/natsclient` + `semengine/model`, world-scoped KV `Store` (`PERSONAS_<world_ns>`), and injected `VerdictContract` (`2d6-pbta/v1`) with zero `vocabulary.Sets()` reads and 100-iteration byte-identical `ToolDefinition` JSON determinism.
- Migrate `internal/{persona,companion,stage,world,payload,mockmodel,boot}` and tests off `semstreams/{agentic*,persona,model/wire}`, keeping `objectstore` inside `boot`'s `agenticManager` until `#7` migrates `service.ComponentManager`.

## Track

`design`: adds Requirements to `fiction-adjudication` and `runtime-composition`, touches multiple capabilities and exported Go packages, and replaces boot-path agentic execution (`internal/boot/`) and durable task-ack/failure semantics.

## Non-goals

- Adopting any `SemTeams` runtime or migrating legacy persisted `semstreams` worlds/persona buckets (100% greenfield ruling).
- Migrating `graph-ingest`, `graph-index`, `processor/rule`, `pkg/lifecycle`, `objectstore`, or `service.ComponentManager` to `SemEngine` (#7) or removing `semstreams` from `go.mod` (#8).
- External `semvocab/shacl` RPG ruleset packs (#15) or live-provider inference in default CI.

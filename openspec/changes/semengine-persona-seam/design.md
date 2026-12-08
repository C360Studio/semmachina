# Design: Replace SemStreams Agentic and Persona Packages per ADR-001

## Context

Verified in this session against `semengine@v0.1.0-alpha.11` in `GOMODCACHE` and this worktree:

- `internal/persona/{schema,verdict,narration,casekeeper,spec,register}.go` import `semstreams/agentic`, `semstreams/model`, and `semstreams/processor/agentic-tools`; `schema.go:144,342-357` reads package-global `vocabulary.Sets()` and `verdict.go:113,150,196` validates against package constants.
- `internal/companion/executor.go:13,57-210` implements `agentic` tool execution and `Exhaust` for companion decisions; `internal/mockmodel/handler.go:12-14,168,259,438` imports `semstreams/model` and `semstreams/model/wire`.
- `internal/stage/{spawn,companion,loopfailure}.go` wrap `semstreams/agentic` `TaskMessage` / `LoopFailedEvent` in `semstreams/message` (`// shortcut:` comments targeting `#6`); `internal/payload/registry.go:12,118` mirrors `semstreams/agentic.RegisterPayloads`.
- `internal/world/{package,catalog}.go` and `internal/boot/{world,experience,engine}.go` decode and seed `semstreams/persona.Persona` into broker-global `PERSONAS` (`boot/world.go:448-471`).
- `internal/boot/components.go:73-94,267-309` composes `objectstore` + `semstreams/processor/agentic-{tools,model,loop}`; `internal/boot/checks.go:315-375` checks `agent.request.>` and `tool.execute.>` bridge consumers; `internal/resume/pending.go:378-408,522-540` discovers the durable `agent.task.*` consumer on `AGENT` and reads `payload.metadata[turn_entity_id]`.
- `semengine@v0.1.0-alpha.11/model/{registry,httpclient}.go` provides `Registry`, `RegistryReader`, `EndpointConfig`, `ResolveEndpointWithConfig`, `NewHTTPClient`, and `HTTPClientOptionsFromEndpoint`, and ships no `agentic/`, `persona/`, or `model/wire/` packages.

## Goals / Non-Goals

- **Goals:** Eliminate all `semstreams/{agentic*,persona,model/wire}` imports from `internal/{mockmodel,persona,companion,stage,world}` and retire `agentic-{loop,model,tools}` + `semstreams/persona` in `internal/boot`; ship SemMachina's owned bounded persona runner, attributable spend events, world-scoped persona KV store, and injected `VerdictContract` (`2d6-pbta/v1`) with 100-iteration byte-identical `ToolDefinition` JSON determinism; keep `task verify` and Docker test lanes green.
- **Non-Goals:** Migrating `graph-{ingest,index}`, `rule`, `lifecycle`, `objectstore`, or `service.ComponentManager` (`#7`); removing `semstreams` from `go.mod` (`#8`); adopting `SemTeams` runtime; migrating pre-cutover persisted `PERSONAS` buckets (greenfield ruling); external `semvocab/shacl` packs (`#15`).

## Decisions

### D1. Owned in-process bounded persona runner on `AGENT` stream vs. 3-component NATS-hopping topology
- **Option A (Recommended):** Build a narrow, in-process bounded `persona.Runner` on `semengine/{natsclient,model,message}` plus shared OpenAI wire types in `internal/modelwire` (reused by `internal/mockmodel`). `Runner` binds one durable consumer on `AGENT` (`agent.task.*`, explicit ack + heartbeat), preserving `resume.WorkQueues.taskAckFloor` (`internal/resume/pending.go:378-408`). For each task, it loads world-scoped role fragments, resolves the endpoint via `semengine/model.ResolveEndpointWithConfig` + `model.NewHTTPClient`, runs `1..min(task.MaxIterations, runnerCeiling)` iterations, enforces the per-task single-tool allowlist, injects immutable `task.Metadata` onto every `ToolCall`, feeds `ToolErrorInvalidArgs` back as a `role:"tool"` message for in-loop self-correction, preserves content-first `ObjectStore` writes, emits an attributable `ModelCallEvent` (`agent.spend.<role>`) per HTTP call (M7), and publishes `LoopFailedEvent` (`agent.failed.<loop_id>`, `Reason:"max_iterations"` on cap exhaustion) before acking on terminal failure (M5). In `internal/boot`, `agenticManager` retains `objectstore` until `#7`, `StepAgentic` starts `objectstore` + `persona.Runner`, and `checkAgenticBridges` becomes `checkPersonaRunnerReady` (`agent.task.*` durable consumer + registered terminal tools).
  - *Cost:* Focused ~450 LOC in `internal/persona` + `internal/modelwire`; deletes 2 NATS hops and 3 legacy processors.
  - *Blast radius:* `internal/{modelwire,mockmodel,persona,companion,stage,world,payload,boot}` + tests.
  - *Forecloses:* Out-of-process model/tool bridges until post-MVP multi-node scaling.
- **Option B:** Replicate SemStreams' 3-component NATS-hopping `agentic-{loop,model,tools}` + `AGENT_LOOPS` KV.
  - *Cost:* 3x code, 4 extra JetStream subjects, correlation-ID state machine, and KV liveness hazards (`resume/pending.go:88-95`).
  - *Forecloses:* Direct unit-testability and minimal blast radius.
- **Adopter seam:** Every persona role registers a `persona.ToolExecutor` in `persona.ToolRegistry` and declares a `persona.Spec`; missing registrations fail `boot` preflight before any turn runs.

### D2. World-scoped persona KV store (`PERSONAS_<world_ns>`) vs. broker-global `PERSONAS`
- **Option A (Recommended):** Define `persona.Record` (JSON-compatible with existing `fixtures/worlds/*/personas/*.json`: `id`, `category`, `priority`, `content`, `roles`, `description`, strict `DisallowUnknownFields`, non-empty `roles`) and `persona.Store` backed by a world-scoped NATS KV bucket (`PERSONAS_<world_ns>` via `semengine/natsclient`), seeded idempotently at `StepPersonas` and assembled in deterministic `(category, priority, id)` order. Under the greenfield ruling, zero migration or fallback read from broker-global `PERSONAS` is added.
  - *Cost:* ~120 LOC; zero fixture JSON changes.
  - *Blast radius:* `internal/persona`, `internal/world/{package,catalog}.go`, `internal/boot/{world,experience,engine}.go`.
  - *Forecloses:* Cross-world sharing of broker-global `PERSONAS` (retired by ADR-001).
- **Option B:** Retain broker-global `PERSONAS` with world-prefixed keys.
  - *Cost:* Keeps shared-bucket coupling across worlds. *Forecloses:* Per-world KV lifecycle isolation.
- **Adopter seam:** Callers construct `persona.NewStore(seClient, worldNS)` with a validated non-empty `worldNS`; empty or invalid `worldNS` fails closed at construction.

### D3. Injected `VerdictContract` (`2d6-pbta/v1`) with canonical sorting
- **Option A (Recommended):** Introduce value type `persona.VerdictContract` built by `persona.DefaultVerdictContract()` (`2d6-pbta/v1`), holding canonically sorted closed enums (`plausibility`, `risk`, `consequence`, `modifier_sources`, `effect_types`, `attributes`, `statuses`, `relations`), band definitions, and modifier bounds. Pass `VerdictContract` explicitly to `verdictToolDefinition(contract)`, `Adjudicator(contract)` / `SpecsWith(contract)`, and `NewVerdictExecutor(contract, store, writer, opts...)` with zero package-global `vocabulary.Sets()` reads in `internal/persona`, keeping `Strict: false` and the outer `submit_verdict` envelope engine-fixed. Pin a 100-iteration byte-identical `json.Marshal(ToolDefinition)` test for prompt-prefix cache stability.
  - *Cost:* Clean constructor injection; single source of truth for schema and executor validation.
  - *Blast radius:* `internal/persona/{schema,verdict,spec,register}.go`, `internal/boot/{components,engine}.go`, and tests.
  - *Forecloses:* Nothing; `#15` feeds `BuildVerdictContract` from `semvocab/shacl` directly into this seam.
- **Option B:** Defer `VerdictContract` injection to `#15` and keep `vocabulary.Sets()` in `schema.go`.
  - *Cost:* Violates issue #6 DoD and ADR-001 Decision 4. *Forecloses:* Drift-free schema/executor contract before `#15`.
- **Adopter seam:** Composition roots build one `VerdictContract` at boot and pass it to both `Spec` and `VerdictExecutor`; invalid/zero contracts fail `Validate()` at construction.

### D4. Native `semengine/message` envelopes for agentic payloads in `internal/payload`
- **Option A (Recommended):** Define `TaskMessage`, `LoopFailedEvent`, and `ModelCallEvent` (alongside their pure wire `ToolDefinition` and `ToolChoice` value types) in `internal/payload` so `internal/persona` and `internal/ledger` keep an acyclic dependency graph (`persona -> payload`, `ledger -> payload`, never `payload -> persona`). Register their factories in `payload.RegisterPayloads`, have the runner and stage producers/consumers (`stage.{Spawner,CompanionStage,LoopFailureWatcher}` and `boot.startLoopFailures`) use those types directly with `semengine/message.BaseMessage` and `semengine/message.NewDecoder(e.cfg.Registry)`, and remove the retired `semstreams/agentic.RegisterPayloads` call from `RegisterLegacyPayloads` (`internal/payload/registry.go:118`).
  - *Cost:* Zero import cycles, zero aliases or adapter packages; deletes all `semstreams/agentic` and `legacymsg` shortcuts from `internal/stage` and `internal/payload`.
  - *Blast radius:* `internal/payload`, `internal/persona`, `internal/stage`, `internal/boot/engine.go:1039`.
  - *Forecloses:* Interoperating with retired `semstreams/processor/agentic-loop`.
- **Option B:** Keep `semstreams/message` on `AGENT` until `#7` or put payloads in `internal/persona` with callback registration.
  - *Cost:* Retains dead `legacymsg` shortcuts or adds indirection/import-cycle risk. *Forecloses:* Clean acyclic `semengine/message` cutover in `#6`.
- **Adopter seam:** Binaries calling `payload.RegisterPayloads(reg)` automatically register `TaskMessage`, `LoopFailedEvent`, and `ModelCallEvent`; `LoopFailureWatcher` decodes through the main `semengine` payload registry.

## Risks / Trade-offs

- **Provider error & timeout classification:** `Runner` must distinguish retryable transient transport/5xx/429 errors (bounded backoff inside per-call timeout) from non-retryable 4xx/malformed-response failures so mockmodel refusals (400) fail once immediately without spinning retries.
- **Boot compatibility until `#7`:** `boot.Config.Models` moves to `*semengine/model.Registry`; `boot`'s legacy `semstreams` `ComponentManager` (`graph`, `objectstore`, `rule`) receives `ModelRegistry: nil` since none of those components invoke LLMs.

## Migration Plan

1. Add `internal/modelwire` and migrate `internal/mockmodel` to `internal/modelwire` + `semengine/model`.
2. Define `TaskMessage`, `LoopFailedEvent`, `ModelCallEvent`, and `ToolDefinition`/`ToolChoice` in `internal/payload` registered in `payload.RegisterPayloads` (removing `semstreams/agentic` from `RegisterLegacyPayloads`); add `persona.Record`, world-scoped `persona.Store`, `persona.VerdictContract` (`2d6-pbta/v1`), `ToolCall`/`ToolResult`/`ToolRegistry`, and bounded `persona.Runner`; remove all `vocabulary.Sets()` reads from `internal/persona`.
3. Migrate `internal/{companion,stage,world,payload,boot,ledger,egress,e2e}` off `semstreams/{agentic*,persona,model/wire}` and register agentic payloads in `payload.RegisterPayloads`.
4. Run `task verify`, `task mutate:check`, and Docker integration/e2e/recovery lanes; archive after approving review record.

## Open Questions

- None blocking beyond D1–D4 (approving `proposal.md` accepts each recommended option).

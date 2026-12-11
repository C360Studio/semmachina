# Design: Scene Salience Markers, Background Chronicler Persona, and Deterministic Markdown Egress

## Context

Verified in this session at `4a79dbc338bf7e47da3ae06dc7cfccee47b16ba6` (`SemEngine v0.1.0-alpha.16`):

- `internal/persona/narration.go:155-183`, `schema.go:241-264`, `persona_test.go:536-539,652-658`, `internal/content/narration.go:34-68`, `internal/payload/turnnarration.go:77-92`: `submit_narration` takes `{prose}` (`Strict: true`, flat properties only); `narration.go:162-163` notes salience marks arrive with the chronicler; `TurnNarration` writes only `turn.narration.ref` (`openspec/specs/narration/spec.md:19-28,48-52`).
- `internal/vocabulary/{classes.go:15-50,predicates.go:467-605,references.go:52-76,world.go:130-210}`, `internal/projectioncontract/contracts.go:33-195`, `internal/epistemic/projector.go:446-462`: every `*.ref` predicate requires a unique `ArtifactSlot` (`references_test.go:43-96`); `SemEngine` `graph/entitytext/text.go:18-22,78-96` indexes `world.entity.name` and `world.entity.description` for `graph-lexical` BM25 and `mergedSearch`.
- `internal/world/{catalog.go:24-115,304-390,catalog_test.go:12-41,authoring.go:93-190,rulescope.go:55-96}`: `packs.yaml` parses with `KnownFields(true)`; existing packages (`bellweather-maze`, `catalog_test.go`) omit `salience_threshold` and ship only `adjudicator`/`narrator` (+ `casekeeper`/`companion`); `internal/e2e/{turnloop_test.go,bellweather_test.go}` assert exact `mockmodel` call counts.
- `internal/persona/{spec.go:61-147,runner.go:228-285,transport.go:14-48}`, `internal/resume/pending.go:288,334`, `internal/stage/loopfailure.go:424-439`, `internal/ledger/writer.go:44-46`, `internal/boot/{engine.go:62-188,components.go:25-190,config.go:33-140}`: `AGENT` captures `agent.>`, while `resume.WorkQueues` scans only `persona.TaskSubjectFilter` (`agent.task.*`); `Runner` owns bounded loops, `PERSONA_DISPATCH` single-billing replay guard, `agent.spend.<role>` (M7), and `agent.failed.<loop_id>` (M5); `LoopFailureWatcher` currently marks turns `failed` on any `LoopFailedEvent`.
- `SemEngine v0.1.0-alpha.16` (`go list github.com/c360studio/semengine/...`): ships `output/websocket` only (no file-output component); `openspec/project.md:36` assigns chronicle egress to SemMachina.

## Goals / Non-Goals

- **Goals:** Closed `scene.salience.{level,marker}` vocabulary + per-mechanics-pack `salience_threshold`; background-priority `chronicler` persona reusing `persona.Runner` (`M2`/`M5`/`M7`) without failing completed turns; ObjectStore-first vignette + BM25-indexable, secret-safe `world.chronicle` entity with provenance references; gap-free deterministic `chronicles/<campaign>/<seq>-<slug>.md` atomic export and restart repair; token-free `mockmodel` E2E proof.
- **Non-Goals:** Upstream `SemEngine` changes, #14's prompt retrieval injection of `world.chronicle` entities, whole-manuscript compilation, extra JetStream streams or KV buckets, or Web UI chronicle views.

## Decisions

### D1. Closed `scene.salience.*` vocabulary, flat `submit_narration` salience tag, and opt-in `packs.yaml` threshold
- **Option A (Recommended):** Register closed `SalienceLevel` (`none`, `low`, `moderate`, `high`, rank `0..3`), `SalienceMarker` (`none`, `character-death`, `critical-outcome`, `case-milestone`, `narrative-turn`), and `SalienceThreshold` (`disabled`, `low`, `moderate`, `high`), plus `scene.salience.{level,marker,turn}` on `EntityKindScene` (admitted in `SceneStateContract` group `"salience"`). Reserve `scene.salience.*` (`domainAndCategory`) and `chronicle.*` (`wholeDomain`) in `internal/world/rulescope.go:132-214` so downloaded world rules cannot spoof billed chronicler calls or forge chronicle provenance. Extend `submit_narration` with flat enum `salience` (`Strict: true`; omitted raw JSON key defaults to `"none"` in `parseNarrationArgs` while invalid/empty values fail closed; `content.Narration` stores `Salience`, and `TurnNarration` still projects only `turn.narration.ref`). Split `mechanicsPackWire` in `packs.yaml` with optional `salience_threshold` (default `"disabled"` when omitted or when `packs.yaml` is absent; when non-`"disabled"`, `LoadPackage`/`PlanInstantiation` requires the paired `persona_pack` to cover `chronicler`). Post-turn salience resolves deterministically from committed turn facts as `max(structuralCommitSalience, narratorSalience)` (`character.status.current == "dead"` in committed effects -> `high`/`character-death`; `RequiresRoll && Risk == RiskHigh && (RollTotal == 2 || RollTotal == 12)` -> `high`/`critical-outcome`; mystery case entering `denouement` -> `high`/`case-milestone`; narrator `salience > none` -> `narrative-turn`).
  - *Cost:* ~160 LOC across `vocabulary`, `world`, `content`, `persona`, `projectioncontract` + unit/property tests.
  - *Blast radius:* Vocabulary registry, `packs.yaml` loader, `submit_narration` schema/parser, `starter/packs.yaml`.
  - *Forecloses:* Free-text salience prose parsing (M1), mutating turn entities with non-`turn.*` triples, and unscripted chronicler calls on legacy fixtures.
- **Option B:** Project salience triples onto the `turn` entity and default omitted `salience_threshold` to `"moderate"` across all packages.
  - *Cost:* Breaks `narration/spec.md:19-28`, `catalog_test.go:12-41`, and `bellweather_test.go` unscripted call budgets. *Forecloses:* Drop-in compatibility for packages without `chronicler`.
- **Adopter seam:** Package authors enable chronicling by setting `salience_threshold: low|moderate|high` on a `mechanics_packs` entry in `packs.yaml` and including a `chronicler` persona in the paired `persona_packs` entry. If they do nothing, `salience_threshold` defaults to `"disabled"` and existing packages/scripts run unchanged.

### D2. Durable `semmachina.turn.resolved` intake and background-priority `agent.background.chronicler` lane in `persona.Runner`
- **Option A (Recommended):** Bind durable `TURN_STAGES` consumer `semmachina-chronicler-intake` on `semmachina.turn.resolved` (ignoring `failed` turns): reconcile resolved `scene.salience.{level,marker,turn}` onto the scene entity, and when threshold-eligible, publish deterministic deduplicated `TaskMessage` (`TaskID = "chronicler-" + turnID`) to `agent.background.chronicler` on `AGENT`. Extend `persona.Runner` with `RoleChronicler` (`SlotLarge`, capability `chronicling`, `MaxIterations = 2`, `Timeout = 120s`, flat `Strict: true` `submit_chronicle{title,summary,prose}`) and a second durable consumer (`semmachina-persona-background` filtering `agent.background.*`, serialized 1-at-a-time) that waits on an interactive-idle condition before starting model calls whenever any `agent.task.*` slot is `inFlight`. Route `RoleChronicler` `LoopFailedEvent`s in `stage.LoopFailureWatcher` to a non-turn-failing handler so chronicler cap/model failures never mark a `complete` turn `failed`.
  - *Cost:* ~220 LOC across `internal/persona/`, `internal/stage/loopfailure.go`, `internal/chronicler/`, `internal/boot/`, and `configs/*.json`.
  - *Blast radius:* `persona.Runner`, `LoopFailureWatcher`, `boot.Engine`, model registry configs (`"chronicling"` capability).
  - *Forecloses:* Polling `ENTITY_STATES` scenes (which loses consecutive salient turns in one scene), polluting `resume.WorkQueues` (`agent.task.*`), or duplicating a second LLM loop outside `Runner`.
- **Option B:** Trigger chronicler via a reactive `processor/rule` watch on `scene.salience.*` or share `agent.task.*`.
  - *Cost:* Per-entity rule coalescing/iteration caps drop back-to-back salient turns; sharing `agent.task.*` contends with live turns and trips `resume.WorkQueues`. *Forecloses:* Per-turn completeness and interactive priority.
- **Adopter seam:** Instance configs declare `"chronicling"` in `model_registry.capabilities` (`persona.CheckRegistryAll` fails closed at boot if missing). Developers doing nothing to turn-sequencing rules retain untouched interactive turn stages.

### D3. ObjectStore-first `ChronicleVignette` and BM25-indexable, secret-safe `world.chronicle` entity
- **Option A (Recommended):** Add `EntityKindChronicle = "chronicle"` (`<org>.<platform>.<world_ns>.world.chronicle.<turnID>`, public in `epistemic.Projector`) and unique storage-ref predicate `chronicle.vignette.ref` (slot `"vignette"`, `ObjectStore` key `chronicle/<turnID>/vignette`), plus provenance/index predicates (`world.entity.{kind,name,description}`, `chronicle.entry.{sequence,slug}`, `chronicle.salience.{level,marker}`, `chronicle.source.{scene,location,actor}`, `chronicle.provenance.{turn-id,narration-ref,verdict-ref,roll-ref,effects-ref}` using `-ref` suffixes so `ArtifactSlot` uniqueness holds). Assemble chronicler prompt context from the centralized `epistemic.NarratorAudience` (or `DenouementAudience` once a mystery case enters `denouement`) projection plus committed turn artifacts. `ChroniclerExecutor` writes `*content.ChronicleVignette` to `ObjectStore` first, then creates-or-verifies `world.chronicle.<turnID>` via `ChronicleBirthContract`.
  - *Cost:* ~190 LOC across `vocabulary`, `content`, `epistemic`, `projectioncontract`, and `chronicler`.
  - *Blast radius:* Vocabulary/reference tables, `content.Store`, `epistemic.Projector` public allowlist, `projectioncontract`.
  - *Forecloses:* Inlining vignette prose in KV triples (M3), `ArtifactSlot` collisions, and leaking unrevealed mystery solutions into lore.
- **Option B:** Inline vignette prose in `world.entity.description` or store chronicles only in `ObjectStore` without graph entities.
  - *Cost:* Violates M3/`MaxFactTextBytes` or deprives #14's `graph-lexical`/`mergedSearch` of graph-retrievable lore entities. *Forecloses:* GraphRAG lore retrieval.
- **Adopter seam:** #14's lore retriever queries `world.chronicle` entities directly (`world.entity.name` = title, `world.entity.description` = summary, `chronicle.source.*` edges, `chronicle.vignette.ref` for full prose); callers doing nothing never hit `MaxFactTextBytes` or secret leakage.

### D4. Gap-free sequence derivation from `ENTITY_STATES` and atomic `<chronicle_dir>/<campaign>/<seq>-<slug>.md` egress
- **Option A (Recommended):** Derive `chronicle.entry.sequence` (`1..N`) inside the serialized `ChroniclerExecutor` by reading `<prefix>.world.chronicle.<turnID>` first (reusing its committed sequence on retry) or scanning `<prefix>.world.chronicle.` via `EntitiesWithPrefix` (`max + 1`, zero new KV buckets and zero sequence gaps on failed tasks). Derive `chronicle.entry.slug` via a pure ASCII lower-kebab slugger (`[a-z0-9]+(-[a-z0-9]+)*`, `<= 48` bytes, fallback `"vignette"`). Add optional `ChronicleDir string` (`json:"chronicle_dir,omitempty"`) on `boot.Config`: when non-empty, atomically write `<ChronicleDir>/<world_ns>/<04d-seq>-<slug>.md` (`os.CreateTemp` + `os.Rename`) with fixed-order YAML frontmatter + `# <Title>\n\n<Prose>\n` after graph commit, and run a boot-time reconciliation pass over committed `world.chronicle` entities + `ObjectStore` to repair any missing file after a crash.
  - *Cost:* ~140 LOC in `internal/chronicler/export.go` + `boot.Config` field + property/recovery tests.
  - *Blast radius:* `internal/chronicler/`, `internal/boot/{config,components,engine}.go`.
  - *Forecloses:* Extra sequence KV buckets, sequence gaps when an LLM call fails, partial `.md` files, and path traversal.
- **Option B:** Allocate sequences from a separate KV counter before running the chronicler or skip boot file repair.
  - *Cost:* Extra KV bucket + permanent sequence gaps on failed tasks or missing `.md` files if killed between graph commit and rename. *Forecloses:* Contiguous chapter numbering.
- **Adopter seam:** Setting `chronicle_dir` (e.g. `"chronicles"`) emits `chronicles/<world_ns>/0001-<slug>.md`; leaving `chronicle_dir` empty keeps runtime broker-only while still persisting `ObjectStore` vignettes and `world.chronicle` entities.

## Risks / Trade-offs

- **Prefix scan for sequence allocation:** `EntitiesWithPrefix` over `<prefix>.world.chronicle.` scales linearly with committed chronicles per campaign (dozens to low hundreds in MVP); zero-bucket simplicity wins under Ponytail (`// shortcut: linear chronicle prefix scan, upgrade to indexed sequence state if campaigns exceed 5,000 chronicles`).
- **Interactive yield latency:** An already in-flight chronicler HTTP call finishes its current iteration before yielding; queued or multi-iteration calls yield immediately whenever an interactive turn slot is active.

## Migration Plan

1. Add closed salience/chronicle vocabulary, `SceneStateContract("salience")` + `ChronicleBirthContract`, `content.ChronicleVignette`, `packs.yaml` `salience_threshold`, and flat `submit_narration.salience`.
2. Add `RoleChronicler`, `submit_chronicle`, `Runner` background consumer (`agent.background.*`) with interactive priority, non-turn-failing `LoopFailureWatcher` branch, and `"chronicling"` in `configs/*.json`.
3. Add `internal/chronicler` (salience intake, secret-safe prompt assembly, ObjectStore-first executor, atomic Markdown exporter + boot file repair), wire into `internal/boot`, author `starter`/`bellweather-maze` `chronicler.json`, and verify via `task verify` and `task default`.

## Open Questions

- None. All four decisions (D1–D4) carry recommended options accepted at the `spec:queue` digest.

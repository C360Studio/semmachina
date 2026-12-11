# Scene Salience Markers, Background Chronicler Persona, and Deterministic Markdown Vignette Egress

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Score memorable moments from a closed significance scale and gate chronicling per mechanics pack.** Triggered whenever a turn finishes narration. The narrator tags the moment's significance from a fixed four-level scale, the engine combines that tag with committed high-stakes roll outcomes, character deaths, and story milestones to record the scene's latest significance and reason while reserving significance and chronicle facts against untrusted rule tampering, and a chronicle entry is queued only when the selected mechanics pack enables a significance threshold and the turn meets it; existing worlds that set no threshold keep chronicling off by default.
- **Run the chronicler in a single background lane that yields to live player turns and never fails a finished turn.** Triggered when a resolved turn meets the active mechanics pack's significance threshold. The chronicler drafts its polished vignette in the background whenever no interactive turn step is using a model, records attributable model spend, and isolates any chronicler retry limit or model failure so an already completed player turn never rolls back or stalls.
- **Store vignette prose in object storage first and project a public lore record with full source provenance and secret filtering.** Triggered when the chronicler submits a finished vignette. Full vignette prose is written to durable object storage before creating a searchable chronicle record in the world graph carrying the entry's title, short summary, participants, place, scene, and turn references, while filtering chronicler context through the same audience rules as narration so unrevealed mystery solutions never leak into lore.
- **Assign gap-free chapter numbers from committed chronicle history and export deterministic Markdown files.** Triggered whenever a chronicle record commits when disk export is configured, and rechecked on startup. Each campaign assigns sequential chapter numbers from its committed chronicle records with no extra storage bucket, writes an atomic Markdown file named by campaign, padded sequence number, and title slug with structured frontmatter and prose, and repairs any missing file on restart without duplicating entries.

## Why

Issue #13 advances Milestone 3 (`Chronicler & Party Buildcraft Foundation`, after #12) by delivering SemMachina's secondary product wedge (`docs/proposals/fiction-first-rpg.md:228-253`): turning salient resolved play moments into durable prose vignettes, searchable in-world lore entities for #14's retrieval loop, and deterministic Markdown chapter files on disk without adding latency or failure coupling to interactive play.

Verified at `4a79dbc`: `internal/persona/narration.go:162-163` defers narrator salience marks until the chronicler consumer arrives; `internal/vocabulary/predicates.go:467-513` defines no `scene.salience.*` or `chronicle.*` predicates; `internal/world/catalog.go:41-56` defines no per-pack salience threshold; `internal/persona/spec.go:61-147` defines no `chronicler` persona or background queue; and `SemEngine v0.1.0-alpha.16` ships no file-egress output component (`openspec/project.md:36` assigns chronicle egress to SemMachina).

## What Changes

- Extend `internal/vocabulary/`, `internal/projectioncontract/`, `internal/world/`, `internal/content/`, and `internal/persona/{schema,narration}.go` with closed `scene.salience.{level,marker,turn}` and `chronicle.*` predicates (both reserved in `rulescope.go`), optional `salience_threshold` on `mechanics_packs` in `packs.yaml` (default `"disabled"` when omitted; requires `chronicler` persona coverage when active), and closed `salience` on `submit_narration` (default `"none"` when omitted; turn projection remains `turn.narration.ref` only).
- Add `RoleChronicler` (`SlotLarge`, capability `chronicling`, `submit_chronicle` terminal tool) and background queue support on `AGENT` (`agent.background.chronicler`) in `internal/persona/`, non-turn-failing `RoleChronicler` loop-failure handling in `internal/stage/loopfailure.go`, and durable post-resolution salience intake + chronicler executor + atomic Markdown exporter (`<chronicle_dir>/<world_ns>/<seq>-<slug>.md`) in `internal/chronicler/` wired in `internal/boot/`.
- Add `"chronicling"` capability to `configs/*.json`, author `personas/chronicler.json` and per-pack `salience_threshold` in `fixtures/worlds/starter` (plus `personas/chronicler.json` in `bellweather-maze`), and prove salience gating, ObjectStore vignette persistence, `world.chronicle` lore projection, secret-canary exclusion, and deterministic Markdown export in unit tests and real-broker `mockmodel` E2E (`internal/e2e/`).

## Track

`design`: introduces `openspec/specs/chronicler/spec.md`, updates `narration`, `experience-packs`, and `graph-projection-writes` capability specs, and wires background chronicler intake and egress in `internal/boot/`.

## Non-goals

- Upstream `SemEngine` substrate work (100% game-repo work; `SemEngine v0.1.0-alpha.16` already provides `ObjectStore`, `ENTITY_STATES`, `TURN_STAGES`, `AGENT`, and `entitytext` indexing of `world.entity.{name,description}`, and ships no file-output component).
- Prompt injection of `world.chronicle` lore into adjudicator/narrator context (owned by issue #14), manuscript book compilation/rewriting beyond per-vignette Markdown files, or new UI routes for browsing chronicles.

# Scene Salience Markers, Background Chronicler Persona, and Deterministic Markdown Vignette Egress

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Combine the narrator's closed significance tag with mechanics-pack significance rules over immutable turn-bound facts while keeping scene projection and dispatch engine-owned.** Triggered whenever a completed turn is archived. The narrator tags the moment's significance from a fixed four-level scale, the selected mechanics pack evaluates its authored significance rules over immutable outcome facts bound to that source turn (raw unmodified dice sums, applied statuses, and turn-bound mystery milestones such as a verified correct accusation rather than current live mystery phase) so late recovery never changes whether an earlier turn qualifies, and the engine updates the scene and queues chronicling only when the pack's threshold is enabled and met; worlds with no threshold keep chronicling off by default.
- **Trigger chronicling from the durable campaign archive and run it in a background lane that yields to live play and never fails a finished turn.** Triggered whenever a completed turn record lands in the campaign archive, including turns repaired during startup recovery. Intake deduplicates late or repeated archive deliveries so each eligible turn chronicles at most once, prevents an older repaired turn from overwriting a newer turn's scene significance, runs the chronicler only while no live player turn step is calling a model, records attributable model spend, and ignores chronicler failures on the already finished turn without adding an extra failure listener.
- **Write vignette prose to object storage first, project a public lore record with optional roll provenance, and route world context through the source turn's accusation check.** Triggered when the chronicler prepares its prompt and submits a finished vignette. Prompt assembly requests the narrator world view through the existing accusation router for that specific source turn—so an earlier investigation turn chronicled after the mystery is solved still withholds the solution while only the solving turn receives it—combines it with an explicit safe field list from committed turn records (handling no-roll turns cleanly with no roll reference), and writes full vignette prose to object storage before creating a searchable chronicle record in the world graph.
- **Number exported Markdown chapters by numeric campaign archive append order with no full-history scan or stored slug copy.** Triggered when a chronicle record commits with disk export configured, and rechecked on startup. Each exported Markdown file uses the source turn's immutable campaign archive append sequence number (minimum four digits, ordered numerically in frontmatter and graph metadata across four-to-five-digit boundaries and late-repaired appends) and an on-demand title slug, writing or repairing missing chapter files atomically on restart with no extra model call.

## Why

Issue #13 advances Milestone 3 (`Chronicler & Party Buildcraft Foundation`, after #12) by delivering SemMachina's secondary product wedge (`docs/proposals/fiction-first-rpg.md:228-253`): turning salient resolved play moments into durable prose vignettes, searchable in-world lore entities for #14's retrieval loop, and deterministic Markdown chapter files on disk without adding latency, missed-turn loss, or failure coupling to interactive play.

Verified at `4a79dbc`: `internal/persona/narration.go:162-163` defers narrator salience marks until the chronicler consumer arrives; `internal/ledger/reconcile.go:69-100` repairs missed terminal turns onto `CAMPAIGN_LEDGER` without archiving live case phase; `internal/accusation/router.go:43-95` and `internal/content/{accusation.go:25-58,caseprogress.go:26-82}` bind solved-case truth and denouement audience authorization to the specific turn's accusation record; `internal/payload/rollresult.go:45-56,138` separates raw `Dice` from `Total`; `internal/persona/spec.go:61-147` defines no `chronicler` persona; and `SemEngine v0.1.0-alpha.16` ships no file-egress component (`openspec/project.md:36`).

## What Changes

- Extend `internal/vocabulary/`, `internal/projectioncontract/`, `internal/world/`, `internal/content/`, and `internal/persona/{schema,narration}.go` with closed `scene.salience.{level,marker,turn,at}` and `chronicle.*` predicates (reserved in `rulescope.go`), optional `salience_threshold` and stateless `SemEngine` `expression`-backed `salience_rules` over immutable turn-bound facts on `mechanics_packs` in `packs.yaml` (default `"disabled"`), and closed `salience` on `submit_narration` (default `"none"`).
- Add `RoleChronicler` (`SlotLarge`, capability `chronicling`, `submit_chronicle`) and background queue `agent.background.chronicler` in `internal/persona/`, bypass interactive turn failure directly on `RoleChronicler` in `internal/stage/loopfailure.go`, and consume `CAMPAIGN_LEDGER` in `internal/chronicler/` with stale-turn scene-salience protection, `accusation.NarrationRouter`-routed audience-safe prompt assembly, ObjectStore-first `world.chronicle` birth, and numeric ledger-append-sequence atomic Markdown export (`<chronicle_dir>/<world_ns>/<seq>-<slug>.md`) wired in `internal/boot/`.
- Add `"chronicling"` to `configs/*.json`, author `personas/chronicler.json`, `salience_threshold`, and `salience_rules` in `fixtures/worlds/starter` (leaving `bellweather-maze` untouched), and prove live-vs-repaired turn eligibility, post-denouement repaired Turn A vs solving Turn B audience isolation, no-roll provenance, raw-request secret-canary exclusion, and ledger-sequence Markdown export/repair in unit tests and token-free `mockmodel` E2E.

## Track

`design`: introduces `openspec/specs/chronicler/spec.md`, updates `narration`, `experience-packs`, and `graph-projection-writes` capability specs, and wires `CAMPAIGN_LEDGER`-driven chronicler intake and egress in `internal/boot/`.

## Non-goals

- Upstream `SemEngine` substrate work (100% game-repo work reusing `SemEngine` `processor/rule/expression`, `ObjectStore`, `ENTITY_STATES`, `CAMPAIGN_LEDGER`, `AGENT`, and `entitytext`).
- Prompt injection of `world.chronicle` lore into adjudicator/narrator context (#14), whole-manuscript compilation beyond per-vignette Markdown files, or Web UI chronicle views.

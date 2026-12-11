# chronicler Specification

## Purpose

Defines closed scene salience projection, CAMPAIGN_LEDGER chronicler intake, PERSONA_DISPATCH-fenced background chronicler execution, ObjectStore-first chronicle vignette and public world.chronicle birth, and numeric ledger-append-sequence Markdown export.

## Requirements

### Requirement: Closed scene salience vocabulary and ordered turn-bound pack rule evaluation
The engine SHALL project latest resolved scene significance onto `EntityKindScene` via closed
predicates `scene.salience.{level,marker,turn,at}`, evaluating ordered pack `salience_rules` over
immutable source-turn facts and choosing the first matching pack rule at the highest level (using
`narrative-turn` only when the narrator's closed `salience` mark is strictly higher, and `none`
with no positive mark) while reserving `scene.salience.*` and `chronicle.*` to the engine.

#### Scenario: Overlapping equal-level pack rules select the first declared rule's marker deterministically
- **WHEN** the active mechanics pack declares `salience_threshold: moderate` and ordered
  `salience_rules` placing `character-death` (`effects.statuses array_contains "dead"`, `high`)
  before `critical-outcome` (`roll.dice_total in [2, 12]` and `verdict.risk eq "high"`, `high`),
  and a high-risk turn rolls raw `[6, 6]` with `+1` modifier (`roll.dice_total = 12`,
  `roll.total = 13`), commits `character.status.current = "dead"`, and exits narration with
  `salience: "high"`
- **THEN** both live intake and replay choose the first matching `high` rule's marker
  (`character-death`, using `narrative-turn` only when narrator `salience` is strictly higher than
  every matching pack rule, and `none`/`none` when neither pack rules nor narrator mark is positive)

#### Scenario: Investigation turn eligibility uses case.accusation_outcome identically live and on repair
- **WHEN** a mystery pack's `salience_rules` match `case.accusation_outcome eq "correct"` (from the
  source turn's `turn.accusation.ref`, normalized to `""` when `not-applicable` or absent, with no
  `case.solved` alias or live `case.lifecycle.phase`), turn A completes during investigation with
  narrator salience `none`, turn B later solves the case (`denouement`), and turn A is evaluated
  both live and when repaired after turn B
- **THEN** turn A evaluates `case.accusation_outcome = ""` (`level = none, marker = none`,
  ineligible) identically both live and after turn B solves the case, while turn B evaluates
  `case.accusation_outcome = "correct"` (`eligible`)

#### Scenario: Package rules cannot read or write salience or chronicle engine namespaces
- **WHEN** a downloadable world package contains a `processor/rule` definition reading or mutating
  any `scene.salience.*` or `chronicle.*` predicate
- **THEN** package loading fails closed before broker touch, naming the offending rule and reserved
  engine boundary

### Requirement: CAMPAIGN_LEDGER intake, PERSONA_DISPATCH duplicate suppression, and background execution
Chronicler intake SHALL consume `PhaseComplete` manifests from `CAMPAIGN_LEDGER`, skipping scene
reconciliation when `EntityKindScene` records a newer `(scene.salience.at, scene.salience.turn)`
and skipping publish if `<prefix>.world.chronicle.<turnID>` exists. Before calling the provider on
`agent.background.chronicler`, `persona.Runner` SHALL check `PERSONA_DISPATCH` for the stable task
identity to suppress duplicates, resume recorded responses, and consume identity on terminal failure.

#### Scenario: Two copies queued before entity birth or after terminal failure buy zero extra calls
- **WHEN** two `chronicler-<turnID>` task deliveries are queued on `agent.background.chronicler`
  before `<prefix>.world.chronicle.<turnID>` exists—either with the first succeeding or with the
  first ending in terminal background failure (`max_iterations`/model/tool/timeout, leaving no
  chronicle entity)—while a newer turn's `scene.salience.at` is already on the scene
- **THEN** the scene preserves the newer turn's `scene.salience.*` triples, the first chronicler
  delivery records `DispatchStateCompleted` for `chronicler-<turnID>` in `PERSONA_DISPATCH` (whether
  committed or terminally failed), and the second delivery is suppressed before provider invocation
  with zero additional model calls or `agent.spend.chronicler` events

#### Scenario: Background chronicler yields to live turns and bypasses turn failure directly
- **WHEN** a chronicler task arrives while an `agent.task.*` turn slot is in flight, or exhausts
  `MaxIterations`
- **THEN** chronicler model calls wait until no interactive slot is in flight, spend is emitted on
  `agent.spend.chronicler`, and `LoopFailureWatcher` ignores `RoleChronicler` directly with no
  extra observer while the completed turn stays `complete`

### Requirement: ObjectStore-first vignette, source-turn accusation routing, and audience-safe fields
`submit_chronicle` (`Strict: true`, flat `title`, `summary`, `prose`) SHALL write the vignette to
`ObjectStore` (`chronicle/<turnID>/vignette`) before birthing public entity
`<org>.<platform>.<world_ns>.world.chronicle.<turnID>` with title, bounded summary,
`chronicle.vignette.ref`, sequence, source edges, and provenance refs (omitting `roll-ref` on
no-roll turns), routing world context via `accusation.NarrationRouter` for the source turn with
audience-safe artifact fields.

#### Scenario: Eligible no-roll turn births searchable world.chronicle without roll-ref or inlined prose
- **WHEN** a salient completed turn with `requires_roll: false` (`manifest.RollRef == ""`) finishes
  `submit_chronicle`
- **THEN** the vignette exists in `ObjectStore` at `chronicle/<turnID>/vignette` before
  `<prefix>.world.chronicle.<turnID>` births with `world.entity.name`, `world.entity.description`
  (`<= MaxFactTextBytes`), `chronicle.vignette.ref`, `chronicle.entry.sequence`,
  `chronicle.salience.{level,marker}`, `chronicle.source.{scene,location,actor}`, and
  `chronicle.provenance.{turn-id,narration-ref,verdict-ref,effects-ref}` (`roll-ref` absent, zero
  inlined prose, and `chronicle` public in `epistemic.Projector`)

#### Scenario: Source-turn accusation router withholds solution from repaired pre-denouement turn
- **WHEN** salient investigation turn A (`turn.accusation.ref` `not-applicable`) is repaired after
  solving turn B (`turn.accusation.ref` `AccusationCorrect`, live case in `denouement`) so both
  turns A and B run chronicling while live case phase is `denouement`
- **THEN** requesting `NarratorAudience` through `accusation.NarrationRouter` for each source turn
  keeps turn A on ordinary `PurposeNarrator` (canonical solution and truth-status canaries absent
  from turn A's raw `chronicler` HTTP request bytes, alongside `PlayerAction.Text`,
  `Verdict.{Scalars,Rationale}` without unselected bands or `CaseDecisionRecord`, optional
  `RollResult.{Dice,ModifierTotal,Total,Band}`, view-verified `EffectBatch.{Band,Intents}`,
  `narrationContext`, and `Narration.{Prose,Salience}`) while authorizing `PurposeDenouement` only
  for solving turn B

### Requirement: Numeric ledger-append-sequence Markdown chronicle export and startup repair
When `chronicle_dir` is configured, each committed `world.chronicle` entry SHALL export atomically
to `<chronicle_dir>/<world_ns>/<04d-seq>-<slug>.md` ordered by numeric `CAMPAIGN_LEDGER` append
sequence (`chronicle.entry.sequence`, minimum width 4 digits widening at `10000+`, permitting gaps
and later repair sequences with no scan or allocator) and an on-demand title slug (`<= 48` bytes,
fallback `"vignette"`, no stored slug). Startup SHALL repair missing files from committed truth.

#### Scenario: Two salient turns separated by an ordinary turn export stable paths across restart
- **WHEN** `chronicle_dir` is configured, turn 1 (ledger sequence `1`) is salient, turn 2 (ledger
  sequence `2`) is ordinary and unchronicled, turn 3 (ledger sequence `3`) is salient, and one
  exported Markdown file is removed before engine restart
- **THEN** `0001-<slug1>.md` and `0003-<slug3>.md` are exported atomically under
  `<chronicle_dir>/<world_ns>/` with deterministic frontmatter (integer `sequence` recording numeric
  ledger append order, `roll_ref` omitted when empty) and `# <Title>` + prose, and restart
  reconstructs the missing file at the identical path with zero additional model calls

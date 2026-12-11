## ADDED Requirements

### Requirement: Closed scene salience vocabulary and immutable turn-bound pack rule evaluation
The engine SHALL project latest resolved scene significance onto `EntityKindScene` via closed
predicates `scene.salience.{level,marker,turn,at}`, combining pack-authored stateless
`salience_rules` over public, immutable facts bound to the source turn with the narrator's closed
`salience` mark while reserving `scene.salience.*` and `chronicle.*` to engine ownership and billed
dispatch.

#### Scenario: Pack-authored salience rules evaluate turn-bound facts including raw dice sum
- **WHEN** the active mechanics pack declares `salience_threshold: moderate` and `salience_rules`
  matching `roll.dice_total in [2, 12]` with `verdict.risk eq "high"` (`high` / `critical-outcome`),
  `effects.statuses array_contains "dead"` (`high` / `character-death`), or turn-bound
  `case.solved eq true` (`high` / `case-milestone`), and a completed turn rolls raw `[6, 6]` with
  `+1` modifier (`roll.dice_total = 12`, `roll.total = 13`)
- **THEN** the engine evaluates the pack's `salience_rules` over the source turn's immutable facts
  without hardcoded Go triggers or live mutable `case.lifecycle.phase`, resolves `high`
  (`critical-outcome`), reconciles `SceneStateContract("salience")`, and enqueues one chronicler task

#### Scenario: Investigation turn eligibility stays identical live and when repaired after denouement
- **WHEN** a mystery pack's `salience_rules` match turn-bound `case.solved eq true` (from the source
  turn's `turn.accusation.ref` `AccusationCorrect` outcome, defaulting to `false`/`""` when
  `not-applicable` or absent), turn A completes during investigation with narrator salience `none`,
  turn B later solves the case (`denouement`), and turn A's manifest is evaluated both live and when
  repaired after turn B
- **THEN** turn A evaluates `case.solved = false` (`salience = none`, ineligible) identically both
  live and after turn B solves the case, while turn B evaluates `case.solved = true` (`eligible`)

#### Scenario: Package rules cannot read or write salience or chronicle engine namespaces
- **WHEN** a downloadable world package contains a `processor/rule` definition reading or mutating
  any `scene.salience.*` or `chronicle.*` predicate
- **THEN** package loading fails closed before broker touch, naming the offending rule and reserved
  engine boundary

### Requirement: CAMPAIGN_LEDGER intake, repaired-turn ordering, and isolated background execution
Chronicler intake SHALL consume `PhaseComplete` manifests from `CAMPAIGN_LEDGER`, skipping scene
salience reconciliation when `EntityKindScene` records a newer `(scene.salience.at, scene.salience.turn)`
and skipping dispatch if `<prefix>.world.chronicle.<turnID>` exists. `chronicler` SHALL run on
`agent.background.chronicler` yielding to in-flight `agent.task.*` slots, emit
`agent.spend.chronicler`, and bypass turn failure directly.

#### Scenario: Repaired manifest triggers chronicler once without overwriting newer scene salience
- **WHEN** an older salient turn missed its live `semmachina.turn.resolved` transition, a newer
  completed turn already projected newer `scene.salience.at` onto the same scene, and
  `ledger.Writer.Reconcile` later appends the older turn's manifest to `CAMPAIGN_LEDGER` (followed
  by a delayed redelivery of that manifest after chronicle creation)
- **THEN** intake preserves the newer turn's `scene.salience.*` triples on the scene entity,
  dispatches and commits the repaired older turn's chronicle exactly once across the delayed
  redelivery, and incurs no second model call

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

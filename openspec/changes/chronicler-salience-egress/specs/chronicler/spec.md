## ADDED Requirements

### Requirement: Closed scene salience vocabulary and mechanics-pack rule evaluation
The engine SHALL project latest resolved scene significance onto `EntityKindScene` via closed
predicates `scene.salience.{level,marker,turn,at}`, combining pack-authored stateless
`salience_rules` over committed turn facts with the narrator's closed `salience` mark while
reserving `scene.salience.*` and `chronicle.*` to engine ownership and billed dispatch.

#### Scenario: Pack-authored salience rules evaluate committed facts including unmodified dice sum
- **WHEN** the active mechanics pack declares `salience_threshold: moderate` and `salience_rules`
  matching `roll.dice_total in [2, 12]` with `verdict.risk eq "high"` (`high` / `critical-outcome`)
  or `effects.statuses array_contains "dead"` (`high` / `character-death`), and a completed turn
  rolls raw `[6, 6]` with `+1` modifier (`roll.dice_total = 12`, `roll.total = 13`)
- **THEN** the engine evaluates the pack's `salience_rules` over the committed turn facts without
  universal hardcoded Go triggers, resolves `max(packRules, narratorSalience) = high`
  (`critical-outcome`), reconciles `SceneStateContract("salience")`, and enqueues one chronicler
  task

#### Scenario: Turn below threshold or pack without matching salience rules skips chronicler
- **WHEN** the active mechanics pack declares `salience_threshold: moderate` (or `disabled`) and a
  completed turn resolves with narrator salience `low` and matches no pack `salience_rules`
- **THEN** `EntityKindScene` reconciles `scene.salience.level = "low"` (`narrative-turn`) and zero
  chronicler tasks or model calls are queued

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

### Requirement: ObjectStore-first vignette, audience-safe prompt fields, and optional roll provenance
`submit_chronicle` (`Strict: true`, flat `title`, `summary`, `prose`) SHALL write the vignette to
`ObjectStore` (`chronicle/<turnID>/vignette`) before birthing public entity
`<org>.<platform>.<world_ns>.world.chronicle.<turnID>` with title, bounded summary,
`chronicle.vignette.ref`, sequence, source edges, and provenance references (omitting `roll-ref` on
no-roll turns), prompted solely from the authorized projection and audience-safe artifact fields.

#### Scenario: Eligible no-roll turn births searchable world.chronicle without roll-ref or inlined prose
- **WHEN** a salient completed turn with `requires_roll: false` (`manifest.RollRef == ""`) finishes
  `submit_chronicle`
- **THEN** the vignette exists in `ObjectStore` at `chronicle/<turnID>/vignette` before
  `<prefix>.world.chronicle.<turnID>` births with `world.entity.name`, `world.entity.description`
  (`<= MaxFactTextBytes`), `chronicle.vignette.ref`, `chronicle.entry.sequence`,
  `chronicle.salience.{level,marker}`, `chronicle.source.{scene,location,actor}`, and
  `chronicle.provenance.{turn-id,narration-ref,verdict-ref,effects-ref}` (`roll-ref` absent, zero
  inlined prose, and `chronicle` public in `epistemic.Projector`)

#### Scenario: Audience-safe artifact field allowlist excludes secret canaries from model request bytes
- **WHEN** a mystery world's case has not entered `denouement` and a salient turn triggers
  `chronicler`
- **THEN** prompt assembly reads only `NarratorAudience` projection plus `PlayerAction.Text`,
  `Verdict.{Scalars,Rationale}` (never unselected bands or private `CaseDecisionRecord`), optional
  `RollResult.{Dice,ModifierTotal,Total,Band}`, view-verified `EffectBatch.{Band,Intents}`,
  actor-authorized `KnowledgeReceipt`/`Testimony` and `CompanionDecision`, and
  `Narration.{Prose,Salience}`, and canonical solution and truth-status canaries are absent from the
  raw `chronicler` HTTP model request bytes

### Requirement: Ledger-sequence Markdown chronicle export and startup repair
When `chronicle_dir` is configured, each committed `world.chronicle` entry SHALL export atomically
to `<chronicle_dir>/<world_ns>/<04d-seq>-<slug>.md` using the source manifest's immutable
`CAMPAIGN_LEDGER` stream sequence (`chronicle.entry.sequence`, permitting gaps with no history scan)
and an on-demand title slug (`<= 48` bytes, fallback `"vignette"`, no stored slug triple). Startup
SHALL repair any missing file from committed graph and `ObjectStore` truth.

#### Scenario: Two salient turns separated by an ordinary turn export stable paths across restart
- **WHEN** `chronicle_dir` is configured, turn 1 (ledger sequence `1`) is salient, turn 2 (ledger
  sequence `2`) is ordinary and unchronicled, turn 3 (ledger sequence `3`) is salient, and one
  exported Markdown file is removed before engine restart
- **THEN** `0001-<slug1>.md` and `0003-<slug3>.md` are exported atomically under
  `<chronicle_dir>/<world_ns>/` with deterministic frontmatter (`roll_ref` omitted when empty) and
  `# <Title>` + prose, and restart reconstructs the missing file at the identical path with zero
  additional model calls

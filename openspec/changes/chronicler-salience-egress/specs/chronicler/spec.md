## ADDED Requirements

### Requirement: Closed scene salience vocabulary and mechanics-pack threshold gating
The engine SHALL record resolved scene significance on `EntityKindScene` via closed predicates
`scene.salience.level` (`none`, `low`, `moderate`, `high`), `scene.salience.marker` (`none`,
`character-death`, `critical-outcome`, `case-milestone`, `narrative-turn`), and
`scene.salience.turn`. Both `scene.salience.*` and `chronicle.*` SHALL be reserved engine
namespaces, and only completed turns meeting an active `salience_threshold` enqueue chronicling.

#### Scenario: Turn below mechanics-pack threshold updates scene salience without invoking chronicler
- **WHEN** the active mechanics pack declares `salience_threshold: moderate` and a completed turn
  resolves with narrator salience `low` and no structural milestone (`character.status.current == "dead"`,
  high-risk roll total `2` or `12`, or mystery `denouement` transition)
- **THEN** post-turn intake computes `max(structural, narrator) = low` (`narrative-turn`),
  reconciles the complete `salience` group (`scene.salience.level`, `scene.salience.marker`,
  `scene.salience.turn`) onto the scene entity, and queues zero chronicler tasks or model calls
  (and failed turns never enqueue chronicling)

#### Scenario: Structural milestone or narrator salience meeting threshold enqueues chronicler once
- **WHEN** the active mechanics pack declares `salience_threshold: moderate` and a completed turn
  either commits `character.status.current == "dead"` (`high` / `character-death`), rolls `2` or
  `12` on a high-risk roll (`high` / `critical-outcome`), enters mystery `denouement` (`high` /
  `case-milestone`), or exits narration with `salience: "high"` (`high` / `narrative-turn`)
- **THEN** the scene entity reconciles the resolved `high` salience level and matching marker, and
  redelivery of the same resolved-turn event publishes at most one deduplicated background
  chronicler task (`TaskID = "chronicler-" + turnID`) for that turn

#### Scenario: Package rules cannot read or write salience or chronicle engine namespaces
- **WHEN** a downloadable world package contains a rule reading or mutating any `scene.salience.*`
  or `chronicle.*` predicate
- **THEN** package loading fails closed before broker touch, naming the offending rule and reserved
  engine boundary

### Requirement: Background-priority chronicler execution isolated from interactive turn completion
The `chronicler` persona SHALL run on `AGENT` subject `agent.background.chronicler` via a
serialized durable consumer (`MaxIterations = 2`, capability `chronicling`) that yields before
starting model calls whenever any interactive `agent.task.*` turn slot is in flight. Chronicler
calls SHALL emit attributable spend on `agent.spend.chronicler`, and any chronicler cap, timeout,
tool, or model failure SHALL emit `LoopFailedEvent` without marking the completed turn `failed`.

#### Scenario: Interactive turn execution takes priority over queued background chronicler work
- **WHEN** a background chronicler task arrives while an interactive turn task (`agent.task.*`) is
  in flight on the persona runner
- **THEN** the background chronicler waits until no interactive turn task is in flight before
  issuing its model request, and interactive turn completion and player delivery are never delayed
  by waiting on chronicler completion

#### Scenario: Chronicler cap exhaustion emits attributable spend and failure without failing the turn
- **WHEN** a queued chronicler task exhausts `MaxIterations` with malformed `submit_chronicle`
  arguments
- **THEN** attributable spend events are recorded on `agent.spend.chronicler`, a `LoopFailedEvent`
  is recorded for `chronicler`, and the source turn remains in phase `complete` with no
  `world.chronicle` entity created

### Requirement: ObjectStore-first vignette persistence and lore-addressable chronicle entity
The chronicler's flat strict `submit_chronicle` tool (`title`, `summary`, `prose`) SHALL write the
vignette artifact to `ObjectStore` (`chronicle/<turnID>/vignette`) before creating public entity
`<org>.<platform>.<world_ns>.world.chronicle.<turnID>` in `ENTITY_STATES` with indexable title and
bounded summary, `chronicle.vignette.ref`, source edges, and turn provenance references (no inlined
prose), prompted only from the narrator-equivalent epistemic projection and committed turn data.

#### Scenario: Vignette writes to ObjectStore before searchable world.chronicle birth
- **WHEN** `submit_chronicle` succeeds for a salient resolved turn
- **THEN** the vignette prose exists in `ObjectStore` at `chronicle/<turnID>/vignette` before
  `<prefix>.world.chronicle.<turnID>` becomes readable in `ENTITY_STATES` carrying
  `world.entity.name` (title), `world.entity.description` (`<= MaxFactTextBytes` summary),
  `chronicle.vignette.ref`, `chronicle.entry.{sequence,slug}`, `chronicle.salience.{level,marker}`,
  `chronicle.source.{scene,location,actor}`, and
  `chronicle.provenance.{turn-id,narration-ref,verdict-ref,roll-ref,effects-ref}` with zero
  inlined prose, and `epistemic.Projector` treats `chronicle` as a public world entity kind

#### Scenario: Undisclosed mystery solution facts never enter chronicler prompts
- **WHEN** a mystery world's case has not entered `denouement` and a salient turn triggers the
  chronicler
- **THEN** chronicler context uses `NarratorAudience` (`DenouementAudience` only after
  `denouement`), and canonical solution and evidence truth-status canaries are absent from the
  chronicler prompt and model request bytes

### Requirement: Deterministic Markdown chronicle export with frontmatter metadata
When `chronicle_dir` is configured, each committed `world.chronicle` entry SHALL export atomically
to `<chronicle_dir>/<world_ns>/<04d-seq>-<slug>.md` using a 1-based gap-free campaign sequence
derived from committed `world.chronicle` entities, a deterministic ASCII lower-kebab title slug
(`<= 48` bytes, fallback `"vignette"`), fixed-order YAML frontmatter, `# <Title>`, and vignette
prose. Startup with `chronicle_dir` set SHALL repair any missing Markdown file from committed truth.

#### Scenario: Consecutive salient turns export gap-free deterministic Markdown chapters
- **WHEN** `chronicle_dir` is configured and two salient turns complete chronicling in sequence
  (even if an intermediate chronicler task exited without committing)
- **THEN** `<chronicle_dir>/<world_ns>/0001-<slug1>.md` and
  `<chronicle_dir>/<world_ns>/0002-<slug2>.md` are written atomically with deterministic
  frontmatter (campaign, template, chronicle ID, sequence, slug, title, turn/scene/location/actor
  IDs, salience level/marker, and artifact storage references) and exact vignette prose, with no
  sequence gap or path traversal outside `<chronicle_dir>/<world_ns>/`

#### Scenario: Restart repairs a missing Markdown file from committed graph and ObjectStore truth
- **WHEN** a `world.chronicle` entity and its `ObjectStore` vignette committed before a crash or
  file removal and the engine restarts with `chronicle_dir` configured
- **THEN** startup reconstructs the byte-identical `<04d-seq>-<slug>.md` file without re-invoking
  the chronicler model or allocating a new sequence number

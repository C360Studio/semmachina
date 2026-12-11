## ADDED Requirements

### Requirement: Scene salience reconciliation and chronicle birth declare projection ownership
Post-turn scene salience updates SHALL reconcile exclusively through `SceneStateContract` group
`salience` (`scene.salience.level`, `scene.salience.marker`, `scene.salience.turn`,
`scene.salience.at`) on `*.*.*.world.scene.*`, and chronicle lore entity creation SHALL execute
exclusively through `ChronicleBirthContract` on `*.*.*.world.chronicle.*` with declared birth
predicates (allowing optional `chronicle.provenance.roll-ref` omission on no-roll turns).

#### Scenario: Scene salience reconciles its complete declared group
- **WHEN** chronicler intake updates a scene entity through `SceneStateContract` group `salience`
- **THEN** the mutation writes the complete (`scene.salience.level`, `scene.salience.marker`,
  `scene.salience.turn`, `scene.salience.at`) group and cannot mutate any other scene predicate

#### Scenario: Chronicle lore entity births through ChronicleBirthContract with optional roll-ref
- **WHEN** the chronicler executor creates `<prefix>.world.chronicle.<turnID>` after storing the
  vignette in `ObjectStore` (with or without `chronicle.provenance.roll-ref`)
- **THEN** creation uses `ChronicleBirthContract` with top-level birth predicates (zero stored slug
  duplicate) and idempotent semantic verification if the entity already exists

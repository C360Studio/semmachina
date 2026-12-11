## ADDED Requirements

### Requirement: Scene salience reconciliation and chronicle birth declare projection ownership
Post-turn scene salience updates SHALL reconcile exclusively through `SceneStateContract` group
`salience` (`scene.salience.level`, `scene.salience.marker`, `scene.salience.turn`) on
`*.*.*.world.scene.*`, and chronicle lore entity creation SHALL execute exclusively through
`ChronicleBirthContract` on `*.*.*.world.chronicle.*` with complete declared birth predicates.

#### Scenario: Scene salience reconciles its complete declared group
- **WHEN** post-turn salience intake updates a scene entity through `SceneStateContract` group
  `salience`
- **THEN** the mutation writes the complete (`scene.salience.level`, `scene.salience.marker`,
  `scene.salience.turn`) group and cannot mutate any other scene predicate

#### Scenario: Chronicle lore entity births through ChronicleBirthContract
- **WHEN** the chronicler executor creates `<prefix>.world.chronicle.<turnID>` after storing the
  vignette in `ObjectStore`
- **THEN** creation uses `ChronicleBirthContract` with complete top-level birth predicates and
  idempotent semantic verification if the entity already exists

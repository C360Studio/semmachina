## MODIFIED Requirements

### Requirement: Reconciliation is complete and revision-aware
Typed births SHALL send top-level triples with entity ID as `RequestID` and copied `Context`
without mutating caller input. Reconciles SHALL fence on authoritative KV revisions, replace or
clear complete groups, reread on `revision_mismatch`, verify convergence on `commit_unknown`, and
never materialize missing targets as stubs. Native exact and batch reads SHALL enforce `SemEngine`
statement-metadata validation strictly with zero legacy lifecycle source backfill.

#### Scenario: An empty desired group clears owned state
- **WHEN** a writer reconciles an admitted group with an explicitly empty complete desired value set
- **THEN** every predicate owned by that group is absent afterward and predicates owned by other
  groups are unchanged

#### Scenario: Create canonicalizes mutation identity without changing producer input
- **WHEN** birth triples arrive with mixed domain-provenance contexts
- **THEN** the mutation sends the entity ID as both `RequestID` and every copied triple `Context`,
  while the caller's entity and triples retain their original contexts

#### Scenario: A concurrent write changes the revision
- **WHEN** reconcile returns `revision_mismatch`
- **THEN** the writer rereads the exact entity and recomputes the transition instead of replaying a
  stale mutation unchanged

#### Scenario: Mutation outcome is unknown
- **WHEN** reconcile returns `commit_unknown`
- **THEN** an exact read must prove the desired group converged before success is recorded, and an
  unclassified outcome remains unresolved rather than being blindly retried

#### Scenario: A relationship names an entity without a birth record
- **WHEN** a graph read follows that relationship target
- **THEN** the target is reported missing and no queryable referential stub occupies its entity key

#### Scenario: Native reads reject malformed source-less records
- **WHEN** `GetEntityExact` or `GetEntities` decodes an entity carrying a source-less triple such as
  `lifecycle.unrelated.value` or `world.transition.label`
- **THEN** both read paths fail closed with a statement-metadata validation error and perform no
  legacy source backfill

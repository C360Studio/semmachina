## MODIFIED Requirements

### Requirement: Raw GraphQL responses become closed DTOs only after full validation
The server SHALL validate the full upstream response (errors, bounds, IDs, path edges, declared
predicate meanings) before building a closed DTO. Reads SHALL use `ExactEntity`, `EntityPage {
entities, next_cursor }`, and `PathSearchResult { entities, paths, truncated }` (`from`, `to`,
`predicate`). Triples SHALL select and accept only `subject`, `predicate`, `object` (reject extra
keys). Retired aliases, `truncated`, and `damagedEntities > 0` SHALL fail closed; no raw/secret leak.

#### Scenario: Raw secret fields are stripped at the boundary
- **WHEN** a fully valid in-scope entity response contains fields or triples outside the closed place
  DTO, including a secret value
- **THEN** the adapter uses only allowlisted facts needed for the DTO and neither logs, caches,
  returns, nor embeds the raw or secret content in an error

#### Scenario: A retired relationship alias is refused
- **WHEN** a connectivity response uses a retired beta.159 alias or omits canonical `from`, `to`,
  and `predicate` fields
- **THEN** the adapter fails the entire response and returns no partial topology

#### Scenario: Declared predicate validation covers literals, known references, and unknown triples
- **WHEN** a map or exact-clock response carries a display name shaped like a six-part entity ID, an
  out-of-world `world.location.current` occupancy triple on a character clock entity, an out-of-world
  `case.solution.method` or `case.solution.motive` reference on a case clock entity, an extra triple
  key (`datatype`/`source`/`timestamp`/`confidence`), or a genuinely unknown predicate
- **THEN** the display name is accepted as text, each out-of-world known reference fails closed with
  no value returned, any extra triple key fails closed, and the genuinely unknown predicate is
  validated structurally and stripped from the DTO

#### Scenario: Damaged entities fail closed
- **WHEN** any GraphQL response carries top-level `extensions.damagedEntities > 0`
- **THEN** the adapter fails the entire projection without returning a partial map or clock DTO

### Requirement: Exhaustive map discovery follows bounded beta.160 pages
Map discovery SHALL use only `entity`, `entitiesByPrefix`, and unfiltered `pathSearch` (`outgoing`,
`maxDepth: 1`, `maxNodes: 500`), never `spatialSearch` or `relationships`. Pagination SHALL follow
`next_cursor` (200/page, ≤10 pages, <1,000 entities, 2,048 triples/entity, 1 MiB/response). ≤999
`pathSearch` calls SHALL accept ≤499 distinct neighbors/place, checking every raw edge's scope
before matching `location.relation.connects-to`. Any breach, `truncated`, or bad edge fails closed.

#### Scenario: A multi-page map is supported
- **WHEN** `entitiesByPrefix` returns fully valid in-scope pages whose opaque cursors terminate
  within every aggregate bound
- **THEN** the adapter completes bounded location and unfiltered `pathSearch` validation before
  returning the exhaustive map DTO

#### Scenario: Pagination cannot claim partial completeness
- **WHEN** a cursor repeats, a continuation follows an empty page, a later page is malformed or out
  of scope, or a configured aggregate bound is reached
- **THEN** the adapter returns no map and makes no spatial query to guess at omitted state

#### Scenario: Spatial search is never an exhaustive fallback
- **WHEN** the exhaustive map is requested at any supported or exceeded size
- **THEN** no `spatialSearch` operation is issued

#### Scenario: A relationship response is unsafe
- **WHEN** `pathSearch` returns an unrelated out-of-scope indexed edge, a dangling or malformed
  edge, or a `location.relation.connects-to` set that disagrees with authored connections
- **THEN** the complete map projection fails without returning a filtered or partial topology

#### Scenario: Per-place neighbor boundary at 499 and 500 distinct neighbors
- **WHEN** a place has 499 distinct outgoing neighbors (`truncated: false`) versus 500 distinct
  outgoing neighbors (`truncated: true` at `maxNodes: 500`)
- **THEN** the 499-neighbor place projects cleanly and the 500-neighbor place fails closed with
  `projection_capacity_exceeded` and no partial map

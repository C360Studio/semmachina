## ADDED Requirements

### Requirement: Strict SemEngine GraphQL contract governs map and clock projection
GraphQL queries SHALL conform strictly to `SemEngine`'s `schema.graphql` using one root field per
request. Triples SHALL select only `subject`, `predicate`, and `object` (never `datatype`,
`context`, or `expires_at`), validated by predicate and JSON type while rejecting any canonical
entity-ID string outside the active world scope. `EntityPage.total`, `truncated: true`, and
top-level `extensions.damagedEntities > 0` SHALL be validated fail-closed.

#### Scenario: Undeclared triple fields and out-of-scope canonical IDs are refused
- **WHEN** an entity response carries an undeclared triple field or a canonical entity-ID string
  outside the active world scope on any triple
- **THEN** the adapter fails the entire projection with no partial map or clock DTO

#### Scenario: Damaged entities or truncated pathSearch fail closed
- **WHEN** a GraphQL response carries `extensions.damagedEntities > 0` or `pathSearch` reports
  `truncated: true`
- **THEN** the adapter fails the entire projection without returning a partial map

### Requirement: Bounded pathSearch replaces relationships for map connectivity
Map connectivity SHALL query `pathSearch` with `startEntity`, `direction: "outgoing"`,
`maxDepth: 1`, `maxNodes: 500`, and `predicates: ["location.relation.connects-to"]` instead of
`relationships` or `spatialSearch`. Each place SHALL admit at most 499 outgoing connections
(`maxNodes: 500`, including `startEntity` at depth 0), require canonical `from`, `to`, and
`predicate` single-edge paths matching authored connections, and fail closed on truncation or
malformed paths.

#### Scenario: Single-hop outgoing pathSearch validates authored place connectivity
- **WHEN** `pathSearch` returns `startEntity` at depth 0, `paths[0]` empty, `truncated: false`,
  and single-edge `location.relation.connects-to` paths matching the location's authored
  connections within exact world scope
- **THEN** the adapter emits the closed place topology without calling `relationships` or
  `spatialSearch`

#### Scenario: Retired aliases, malformed paths, or exceeded node caps fail closed
- **WHEN** a `pathSearch` response uses retired relationship aliases, exceeds 499 outgoing edges,
  sets `truncated: true`, or contains a dangling or out-of-scope edge
- **THEN** the complete map projection fails without returning a filtered or partial topology

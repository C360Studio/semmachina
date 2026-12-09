## ADDED Requirements

### Requirement: Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
`cmd/bellweather-surface-stack` SHALL compose `SemEngine` `graph-query` (Tier 0 defaults) and
`graph-gateway` in one `SemEngine` `ComponentManager` (started `config.Manager`, resolved
`Platform`) over `nats:2.15.3-alpine`, serving `RegisterHTTPHandlers` on an explicit loopback
`/graphql` listener. Zero `github.com/c360studio/semstreams` imports or `go.mod`/`go.sum`
entries SHALL remain in the repository.

#### Scenario: Bellweather read surface boots strictly on SemEngine
- **WHEN** `cmd/bellweather-surface-stack` composes `graph-query` and `graph-gateway` on
  `SemEngine` against `nats:2.15.3-alpine`
- **THEN** `ComponentManager` validates the `graph_queries` port pair, mounts `/graphql` on the
  explicit loopback address, passes `entitiesByPrefix` and `pathSearch` readiness probes, and
  refuses `__schema` introspection with HTTP 400

#### Scenario: Repository contains zero legacy semstreams dependencies
- **WHEN** the module graph and Go sources are inspected after the surface cutover
- **THEN** zero `github.com/c360studio/semstreams` imports, `go.mod` requirements, `replace`
  workarounds, or `go.sum` entries remain anywhere in the repository

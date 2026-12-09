# Migrate Bellweather Surface Stack, Graph-Query, and Strict GraphQL Gateway to SemEngine

Approved-by:
Judged-by: codex (gpt-6.2-astra, medium) sha256:1bbbd54c0c26

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Keep the GraphQL endpoint on an explicit loopback address at the existing path.** Triggered because the new read-only gateway removed its standalone server option and the default service manager binds a wildcard port at a different path. The local acceptance stack discovers the single admitted gateway handler through the existing service-manager pattern, mounts it on the explicit loopback path, and proves it with a real post request rather than relaxing isolation checks.
- **Replace legacy relationship queries with unfiltered single-hop path search and accept its substrate bounds.** Triggered because the strict gateway removes the legacy relationships operation and caps path search at five hundred nodes including the starting place while returning one discovery edge per distinct neighbor. Unfiltered outgoing path search still catches unrelated out-of-scope indexed edges, lowers per-place distinct outgoing neighbor capacity from nine hundred ninety-nine to four hundred ninety-nine (failing closed at five hundred or more), and cannot inspect parallel non-connection edges to an already-connected neighbor; choosing the alternative defers this cutover for an upstream engine query change.
- **Use declared predicate meanings without wire datatype tags, accept only three triple keys, and drop unused page totals.** Triggered because the strict schema omits triple datatype fields and neither map nor clock views use page totals or triple metadata. Selecting only entity lists, cursors, and the three core triple fields rejects extra keys, keeps identifier-shaped display names valid as text, checks known location and entity references against active location or world scope across map and exact-clock reads, and applies structural-only validation before stripping genuinely unknown predicates; choosing the alternative defers cutover for an upstream schema change.
- **Remove the legacy substrate module and its temporary dependency overrides completely.** Triggered because the surface stack is the final legacy consumer. Removing the module and its temporary overrides leaves the repository strictly on the new substrate at the owner-ruled pre-release pin.

## Why

`cmd/bellweather-surface-stack/main.go` and `web/src/lib/server/` still target `semstreams v1.0.0-beta.160`'s unvalidated GraphQL gateway (`relationships`, `Triple.datatype`, `StandaloneServer`) and NATS `2.14.4`, keeping `github.com/c360studio/semstreams` and two temporary `replace` pins in `go.mod`. Issue #8 completes the SemEngine cutover by migrating the read surface, strict GraphQL clients, and surface test fixtures to `SemEngine v0.1.0-alpha.15` (`#8#issuecomment-7552067674`) and removing `github.com/c360studio/semstreams` from `go.mod` and `go.sum`.

## What Changes

- Migrate `cmd/bellweather-surface-stack` (`main.go`, `graphql.go`, `main_test.go`) to `SemEngine` `graph-query`, `graph-gateway`, `service.ComponentManager` + `service.Manager` (`RegisterHTTPHandlers` discovery), `natsclient`, and `nats:2.15.3-alpine`, mounting the single gateway handler on explicit loopback `/graphql` and probing `entitiesByPrefix` + unfiltered `pathSearch`.
- Migrate `web/src/lib/server/world-projection.ts`, `clock-projection.ts`, and surface test fixtures (`world-projection.test.ts`, `clock-projection.test.ts`, `web/tests/player-upstream.mjs`, `web/tests/deployment-isolation/{runtime,listener-proof}.mjs`) to `SemEngine`'s strict `schema.graphql` (unfiltered `pathSearch` replacing `relationships`, no `Triple.datatype`, `EntityPage { entities next_cursor }`, predicate-aware validation, fail-closed on `truncated: true` and `extensions.damagedEntities > 0`).
- Remove `github.com/c360studio/semstreams` and its two temporary `replace` directives from `go.mod`, drop the two dead `semstreams` strings from `internal/ledger/purity_test.go`, and run `go mod tidy` while pinning `semengine` to `v0.1.0-alpha.15` (`#8#issuecomment-7552067674`) and updating `world.EngineVersion`.

## Track

`design`: modifies Requirements in `world-graph-projection`, adds a Requirement in `runtime-composition`, and changes read-surface boot composition and GraphQL wire contracts.

## Non-goals

- Game-repo scope only; no `SemEngine` upstream ask is required (`v0.1.0-alpha.15` verified in `GOMODCACHE`).
- Bumping `semengine` past the owner-ruled `v0.1.0-alpha.15` pin (`#8#issuecomment-7552067674`).
- Migrating `internal/playersocket` to `SemEngine`'s `output/websocket` (`playersocket` already has zero `semstreams` imports).
- Expanding GraphQL schema operations or relaxing loopback/isolation deployment gates.

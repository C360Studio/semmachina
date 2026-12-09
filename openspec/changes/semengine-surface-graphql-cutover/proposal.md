# Migrate Bellweather Surface Stack, Graph-Query, and Strict GraphQL Gateway to SemEngine

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **Keep the GraphQL endpoint on an explicit loopback address at the existing path.** Triggered because the new read-only gateway removed its standalone server option and the default service manager binds a wildcard port at a different path. The local acceptance stack keeps the same loopback-only address and path, preserving the browser deployment isolation boundary without weakening server configuration checks.
- **Move map connectivity and triple validation onto the strict read-only GraphQL contract.** Triggered because the new gateway strictly validates every query against its schema, replaces the legacy relationships query with bounded path search, omits triple datatype fields, and reports damaged entities in response extensions. Map projection queries bounded single-hop outgoing paths capped at four hundred ninety-nine connections per place, fails closed when results are truncated or report damaged entities, and validates triple values by predicate and canonical identifier scope without requesting undeclared fields.
- **Remove the legacy substrate module and its temporary dependency overrides completely.** Triggered because the surface stack is the final consumer of the legacy substrate in the repository. Removing the legacy module and its temporary version overrides leaves the repository strictly on the new substrate at the owner-ruled pre-release pin.

## Why

`cmd/bellweather-surface-stack/main.go` and `web/src/lib/server/` still target `semstreams v1.0.0-beta.160`'s unvalidated GraphQL gateway (`relationships`, `Triple.datatype`, `StandaloneServer`) and NATS `2.14.4`, keeping `github.com/c360studio/semstreams` and two temporary `replace` pins in `go.mod`. Issue #8 completes the SemEngine cutover by migrating the read surface, strict GraphQL clients, and surface test fixtures to `SemEngine v0.1.0-alpha.14` and removing `github.com/c360studio/semstreams` from `go.mod` and `go.sum`.

## What Changes

- Migrate `cmd/bellweather-surface-stack` (`main.go`, `graphql.go`, `main_test.go`) to `SemEngine` `graph-query`, `graph-gateway`, `service.ComponentManager`, `natsclient`, and `nats:2.15.3-alpine`, mounting `graph-gateway` on the explicit loopback `/graphql` listener and probing `entitiesByPrefix` + `pathSearch`.
- Migrate `web/src/lib/server/world-projection.ts`, `clock-projection.ts`, and surface test fixtures (`world-projection.test.ts`, `clock-projection.test.ts`, `web/tests/player-upstream.mjs`, `web/tests/deployment-isolation/{runtime,listener-proof}.mjs`) to `SemEngine`'s strict `schema.graphql` (`pathSearch` replacing `relationships`, no `Triple.datatype`, `EntityPage { entities total next_cursor }`, fail-closed on `truncated: true` and `extensions.damagedEntities > 0`).
- Remove `github.com/c360studio/semstreams` and its two temporary `replace` directives from `go.mod`, drop the two dead `semstreams` strings from `internal/ledger/purity_test.go`, and run `go mod tidy` while keeping `semengine v0.1.0-alpha.14` pinned.

## Track

`design`: adds Requirements across `world-graph-projection` and `runtime-composition`, and changes read-surface boot composition and GraphQL wire contracts.

## Non-goals

- Game-repo scope only; no `SemEngine` upstream ask is required (`v0.1.0-alpha.14` verified in `GOMODCACHE`).
- Bumping `semengine` past the owner-ruled `v0.1.0-alpha.14` pin (`#7#issuecomment-7532281648`).
- Migrating `internal/playersocket` to `SemEngine`'s `output/websocket` (`playersocket` is bidirectional player I/O on `gorilla/websocket` and already has zero `semstreams` imports).
- Expanding GraphQL schema operations or relaxing loopback/isolation deployment gates.

# Tasks: Migrate Bellweather Surface Stack, Graph-Query, and Strict GraphQL Gateway to SemEngine

## 1. Proposal Approval
- [ ] 1.1 Approve proposal, design, and spec deltas. Hold: OPEN-Q proposal awaits owner approval

## 2. Migrate Bellweather Read Surface Stack to SemEngine
- [ ] 2.1 Migrate `cmd/bellweather-surface-stack/main.go` (`main.go:24-30,83-87,126-148,264-317`) to `SemEngine` `graph-query`, `graph-gateway`, `service.ComponentManager` (started `config.Manager`, resolved `Platform`, `nil` manager config), unified `semengine/natsclient.Client`, `nats:2.15.3-alpine` via `testcontainers-go`, and an explicit loopback `/graphql` `http.Server` mounting `graph-gateway`'s `RegisterHTTPHandlers`. Acceptance: `go test -race ./cmd/bellweather-surface-stack/...` passes with zero `semstreams` imports.
- [ ] 2.2 Migrate `cmd/bellweather-surface-stack/graphql.go` (`graphql.go:59-146`) and `cmd/bellweather-surface-stack/main_test.go` (`main_test.go:70-177`) from `relationships` to `SemEngine` `pathSearch` (`startEntity`, `direction: "outgoing"`, `maxDepth: 1`, `maxNodes: 500`, `predicates: ["location.relation.connects-to"]`) and add strict validation tests (truncated, malformed paths, retired aliases, introspection HTTP 400). Acceptance: unit tests and non-destructive `task mutate:check` pass.

## 3. Migrate Web GraphQL Projection Clients and Surface Test Fixtures
- [ ] 3.1 Migrate `web/src/lib/server/world-projection.ts` (`world-projection.ts:23-42,113-163,203-254,424-563`) and `web/src/lib/server/clock-projection.ts` (`clock-projection.ts:77-121`) to `SemEngine` `schema.graphql`: replace `relationships` with `pathSearch` (`maxNodes: 500`, cap 499 connections per place, `truncated: true` -> `projection_capacity_exceeded`), drop `Triple.datatype` while enforcing predicate-typed JSON values and canonical entity-ID scope checks, validate `EntityPage.total`, and fail closed on `extensions.damagedEntities > 0`. Acceptance: `npm --prefix web test` passes.
- [ ] 3.2 Update `web/src/lib/server/world-projection.test.ts`, `web/src/lib/server/clock-projection.test.ts`, `web/tests/player-upstream.mjs` (`player-upstream.mjs:202-265`), and `web/tests/deployment-isolation/{runtime,listener-proof}.mjs` to the strict `SemEngine` GraphQL contract with spec citations and fail-closed tests for `truncated`, `damagedEntities`, undeclared fields, and out-of-scope canonical IDs. Acceptance: `task frontend:test` and `task smoke:surface:isolation` pass.

## 4. Remove `semstreams` from `go.mod` and Verify Full Surface Gates
- [ ] 4.1 Remove `github.com/c360studio/semstreams` and both `replace` directives from `go.mod` (`go.mod:7,104-108`), clean the two dead `semstreams` strings from `internal/ledger/purity_test.go` (`purity_test.go:38-39`), and run `go mod tidy` keeping `github.com/c360studio/semengine v0.1.0-alpha.14` pinned. Acceptance: `git grep 'github.com/c360studio/semstreams' -- '*.go' go.mod go.sum` returns zero matches.
- [ ] 4.2 Run full verification gates: `task verify`, `task test:acceptance`, `task test:e2e`, `task smoke:surface:isolation`, and `task smoke:surface:preflight`, plus `task mutate:check` on non-trivial Go logic. Acceptance: all gates pass with zero skips or warnings.

## 5. Archive OpenSpec Change
- [ ] 5.1 After approving review record, archive `openspec/changes/semengine-surface-graphql-cutover/` to `openspec/changes/archive/<date>-semengine-surface-graphql-cutover/` in one docs-only commit with all tasks checked.

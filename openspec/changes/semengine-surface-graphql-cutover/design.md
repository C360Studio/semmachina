# Design: Migrate Bellweather Surface Stack, Graph-Query, and Strict GraphQL Gateway to SemEngine

## Context

Verified in this session against `semengine@v0.1.0-alpha.14` in `GOMODCACHE` and this worktree:

- `cmd/bellweather-surface-stack/main.go:24-30,83-87,126-148,264-317` is the sole remaining Go file importing `github.com/c360studio/semstreams` (`component`, `config`, `gateway/graph-gateway`, `natsclient`, `processor/graph-query`, `service`, `types`). It starts NATS `2.14.4` via `semstreams/natsclient.NewSharedTestClient`, opens dual NATS clients, passes `{"watch_config":false}` to `NewComponentManager`, and sets `gatewayCfg.StandaloneServer = true` / `BindAddress = graphAddr`. `cmd/semmachina`, `cmd/bellweather-smoke`, `internal/gateway`, and `internal/playersocket` already have zero `semstreams` imports.
- `cmd/bellweather-surface-stack/graphql.go:59-123` probes `entitiesByPrefix` and `relationships(entityId, direction)`.
- `internal/ledger/purity_test.go:38-39` retains two dead `semstreams` strings in `forbiddenImports`. `go.mod:7,104-108` holds `semstreams v1.0.0-beta.160` and two `replace` workarounds (`prometheus/client_golang`, `testcontainers-go`).
- `web/src/lib/server/world-projection.ts:23-42,113-163,203-254,424-464,466-506,524-563` queries `relationships(entityId, direction)` and selects `triples { subject predicate object datatype }` on `entitiesByPrefix` and `entity`. `web/src/lib/server/clock-projection.ts:77-121` validates `triple.datatype`. `web/tests/deployment-isolation/{runtime,listener-proof}.mjs` and `web/tests/player-upstream.mjs:202-265` mirror those shapes.
- In `semengine@v0.1.0-alpha.14`:
  - `gateway/graph-gateway/schema.graphql:6-21` declares ONLY `entity`, `entitiesByPrefix`, `entitiesByPredicate`, and `pathSearch(startEntity, direction, maxDepth, maxNodes, predicates)`. `relationships` is absent (HTTP 400). `Triple` has `{ subject predicate object source timestamp confidence }` (no `datatype`, `context`, or `expires_at`). One root field per request; introspection (`__schema`, `__type`) returns HTTP 400.
  - `gateway/graph-gateway/resolve.go:192-262` and `processor/graph-query/pathsearch.go:48-73,139-172` enforce `maxDepth` 1–10 and `maxNodes` ≤ 500 (including start node at `entities[0]`, `paths[0] = []`, `paths[k]` = edge path to `entities[k]`, `truncated: true` if capped).
  - `gateway/graph-gateway/execute.go:34-38,85-87` emits top-level `extensions.damagedEntities` when indexes omit damaged entities.
  - `gateway/graph-gateway/config.go:25-30` accepts only `ports` and `query_timeout_ms` (no `StandaloneServer`/`BindAddress`); `component.go:139-141` exposes `RegisterHTTPHandlers(prefix, mux)`. `service/service_manager_http.go:75` binds wildcard `:<port>`.
  - `processor/graph-query/config.go:23-42,111-116` defaults `embedding_enabled`, `spatial_enabled`, `temporal_enabled` to `false` (Tier 0) and declares `graph_queries` input matching `graph-gateway`'s `graph_queries` output.
  - `service/component_manager.go:182-214,356-360` requires `config.Manager.Start(ctx)` before `NewComponentManager`, `deps.Platform` equal to `GetConfig().Get().Platform`, empty `rawConfig` (`nil`), and validates port counterparts in `analyzeBootComposition()`.

## Goals / Non-Goals

- **Goals:** Migrate `cmd/bellweather-surface-stack` and `web/src/lib/server/` + surface tests to `SemEngine v0.1.0-alpha.14`; remove `github.com/c360studio/semstreams` and its `replace` directives from `go.mod`/`go.sum`; pass `task verify`, `task test:acceptance`, `task test:e2e`, `task smoke:surface:isolation`, and `task smoke:surface:preflight`.
- **Non-Goals:** Bumping `semengine` past `v0.1.0-alpha.14`; changing `internal/playersocket` transport; relaxing `deployment-config.ts` loopback or `/graphql` path checks; upstream `semengine` changes.

## Decisions

### D1. Loopback HTTP hosting of `graph-gateway` in `cmd/bellweather-surface-stack`
- **Option A (Recommended):** Compose `graph-query` and `graph-gateway` in one `SemEngine` `service.ComponentManager` (started `config.Manager`, resolved `Platform` from `GetConfig().Get().Platform`, `nil` manager config, unified `semengine/natsclient.Client`, `nats:2.15.3-alpine` via `testcontainers-go`), resolve the admitted HTTP handler via `service.ComponentsImplementing[service.HTTPHandler]`, and mount `RegisterHTTPHandlers("", mux)` on an explicit loopback `http.Server` bound to `net.Listen("tcp", opts.graphAddr)`.
  - *Cost:* ~40 LOC in `cmd/bellweather-surface-stack/main.go`. *Blast radius:* `cmd/bellweather-surface-stack/` only. *Forecloses:* Using `service.Manager`'s wildcard `HTTPPort` listener in the acceptance stack.
- **Option B:** Serve `graph-gateway` via `service.Manager` `HTTPPort` (`:<port>/graph-gateway/graphql`).
  - *Cost:* Breaks loopback-only binding (`validateOptions`) and requires relaxing `deployment-config.ts:114` (`/graphql`), `bellweather-surface-contract.mjs`, and `deployment-isolation`. *Forecloses:* Preserving strict `/graphql` + explicit loopback isolation.
- **Adopter seam:** `graph-gateway` has no standalone server config in `SemEngine`; callers needing loopback-only `/graphql` mount `RegisterHTTPHandlers("", mux)` on their own listener while `ComponentManager` owns lifecycle and port validation.

### D2. Strict `SemEngine` GraphQL connectivity and triple validation (`pathSearch`, no `Triple.datatype`)
- **Option A (Recommended):** Replace `relationships` in `world-projection.ts` and `cmd/bellweather-surface-stack/graphql.go` with `pathSearch(startEntity: $startEntity, direction: "outgoing", maxDepth: 1, maxNodes: 500, predicates: ["location.relation.connects-to"]) { entities { id depth } paths { from predicate to } truncated }`. Cap outgoing connections per place at 499 (`MAX_PATH_SEARCH_NODES = 500`, including start node), fail closed with `projection_capacity_exceeded` when `truncated === true`, and cross-check single-edge paths against `location.authoredConnections`. Drop `datatype` from `LOCATIONS_QUERY`/`ENTITY_QUERY` and `parseRawTriple`/`clock-projection.ts`; validate allowlisted predicates by JSON value type (`string` / finite `number` / scoped location ID), reject any string triple object that is a canonical 6-part entity ID outside `scope.basePrefix` (`scope_violation`), accept `EntityPage.total` as non-negative integer, and fail closed (`invalid_upstream`) on top-level `extensions.damagedEntities > 0` or undeclared fields.
  - *Cost:* Updates projection adapter, readiness probe, and web/Go test fixtures. *Blast radius:* `cmd/bellweather-surface-stack/graphql.go`, `web/src/lib/server/{world,clock}-projection*.ts`, `web/tests/{player-upstream,deployment-isolation/*}.mjs`. *Forecloses:* Places with >499 outgoing connections per single `pathSearch` call (matches `SemEngine` `graph.MaxPathSearchNodes`).
- **Option B:** Drop index-backed connectivity queries and read only `entitiesByPrefix` triples.
  - *Cost:* Loses live `graph-index` vs `ENTITY_STATES` divergence detection and `index_not_ready` readiness signaling. *Forecloses:* Index-backed map verification.
- **Adopter seam:** GraphQL clients must never select `datatype` or call `relationships` or introspection (`__schema`/`__type` return HTTP 400); `pathSearch` uses `startEntity`/`direction`/`maxDepth`/`maxNodes`/`predicates` and `maxNodes` ≤ 500.

### D3. Complete `github.com/c360studio/semstreams` removal and `go.mod` cleanup
- **Option A (Recommended):** Delete `github.com/c360studio/semstreams` and both temporary `replace` directives (`go.mod:104-108`), remove the two dead `semstreams` strings in `internal/ledger/purity_test.go:38-39`, and run `go mod tidy` keeping `semengine v0.1.0-alpha.14` pinned.
  - *Cost:* Mechanical cleanup + verification of `testcontainers-go v0.45.0` and `prometheus/client_golang v1.25.0` in Docker lanes. *Blast radius:* `go.mod`, `go.sum`, `internal/ledger/purity_test.go`. *Forecloses:* Importing any `semstreams` package.
- **Option B:** Keep `replace` pins in `go.mod`.
  - *Cost:* Leaves stale `// shortcut:` debt tied to a removed module. *Forecloses:* Clean `go.mod` after cutover.
- **Adopter seam:** Zero `github.com/c360studio/semstreams` imports or module entries exist; `testcontainers-go` and `prometheus/client_golang` resolve to `SemEngine`'s declared versions.

## Risks / Trade-offs

- **Unpinning `testcontainers-go` (`v0.40.0` → `v0.45.0`):** Removing the `semstreams` `replace` upgrades `testcontainers-go` to `SemEngine`'s version; mitigated by running `task test:acceptance`, `task test:e2e`, and `task smoke:surface:preflight` against live Docker NATS containers.
- **Per-place edge cap (`999` → `499`):** `SemEngine` caps `pathSearch` `maxNodes` at 500 (start + 499 neighbors); documented in spec delta and enforced fail-closed via `truncated: true`.

## Migration Plan

1. Migrate `cmd/bellweather-surface-stack/{main,graphql,main_test}.go` to `SemEngine` `graph-query`, `graph-gateway`, `ComponentManager`, loopback HTTP server, `nats:2.15.3-alpine`, and `pathSearch` probe (`D1`, `D2`).
2. Migrate `web/src/lib/server/{world,clock}-projection*.ts` and `web/tests/{player-upstream,deployment-isolation/*}.mjs` to strict `SemEngine` `schema.graphql` (`D2`).
3. Remove `semstreams` from `go.mod` + `internal/ledger/purity_test.go`, run `go mod tidy` (`D3`), run all required verification lanes + mutation check, and archive after review approval.

## Open Questions

- None blocking; all substrate pin (`v0.1.0-alpha.14`, `#7#issuecomment-7532281648`) and greenfield zero-`semstreams` rulings are already on record.

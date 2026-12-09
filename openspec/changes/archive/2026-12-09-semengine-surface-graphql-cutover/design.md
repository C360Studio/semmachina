# Design: Migrate Bellweather Surface Stack, Graph-Query, and Strict GraphQL Gateway to SemEngine

## Context

Verified in this session against `semengine@v0.1.0-alpha.15` in `GOMODCACHE` and this worktree:

- `cmd/bellweather-surface-stack/main.go:24-30,83-87,126-148,264-317` is the sole remaining Go file importing `github.com/c360studio/semstreams`. `cmd/semmachina`, `cmd/bellweather-smoke`, `internal/gateway`, and `internal/playersocket` already have zero `semstreams` imports.
- `cmd/bellweather-surface-stack/graphql.go:59-123` probes `entitiesByPrefix` and `relationships(entityId, direction)`. `internal/boot/components.go:281,578-582` registers `*service.ComponentManager` on `*service.Manager` (`services.RegisterInstance("component-manager", manager)`) and discovers components with `service.ComponentsImplementing[T](services)`.
- `internal/world/place.go:76-119` defines location authoring (`location.relation.connects-to`); `internal/vocabulary/world.go:164-195` (`referenceObjectKinds` / `IsEntityReference`) is the authoritative classification of entity-valued world predicates (including `case.solution.method` and `case.solution.motive`), alongside runtime pointers `player.turn.{current,resolved}` and `turn.action.{player,scene}` (`internal/vocabulary/predicates.go:33-35,245,291`). `internal/ledger/purity_test.go:38-39` retains two dead `semstreams` strings; `go.mod:7,104-108` holds `semstreams v1.0.0-beta.160` and two `replace` workarounds.
- `web/src/lib/server/world-projection.ts:23-42,113-163,203-254,424-563` and `clock-projection.ts:77-121` select `Triple.datatype` and query `relationships`. `web/tests/{player-upstream,deployment-isolation/{runtime,listener-proof}}.mjs` mirror those shapes.
- In `semengine@v0.1.0-alpha.15`:
  - `gateway/graph-gateway/schema.graphql:6-21` declares ONLY `entity`, `entitiesByPrefix`, `entitiesByPredicate`, `pathSearch(startEntity, direction, maxDepth, maxNodes, predicates)`. `relationships` is absent (HTTP 400). `Triple` has `{ subject predicate object source timestamp confidence }` (no `datatype`/`context`/`expires_at`). One root field per request; introspection returns HTTP 400.
  - `gateway/graph-gateway/resolve.go:192-262` and `processor/graph-query/pathsearch.go:48-73,139-172` cap `maxNodes` at 500 (start at `entities[0]` + up to 499 distinct neighbors), return one discovery edge per distinct neighbor, and set `truncated: true` if capped. `execute.go:34-38,85-87` emits `extensions.damagedEntities`.
  - `gateway/graph-gateway/config.go:25-30` accepts only `ports` and `query_timeout_ms` (`component.go:139-141` implements `RegisterHTTPHandlers(prefix, mux)`, NOT `service.HTTPHandler.OpenAPISpec()`). `service/service_manager_http.go:75,280-284` binds wildcard `:<port>` and discovers gateways via the single-method `RegisterHTTPHandlers(string, *http.ServeMux)` interface.
  - `processor/graph-query/config.go:23-42,111-116` defaults `embedding_enabled`/`spatial_enabled`/`temporal_enabled` to `false`. `service/component_manager.go:182-214,356-360` requires `config.Manager.Start(ctx)` before `NewComponentManager`, `deps.Platform == GetConfig().Get().Platform`, and `nil` manager config.

## Goals / Non-Goals

- **Goals:** Migrate `cmd/bellweather-surface-stack` and `web/src/lib/server/` + surface tests to `SemEngine v0.1.0-alpha.15` (`#8#issuecomment-7552067674`); replace contradicted `world-graph-projection` requirements via `MODIFIED` deltas; remove `semstreams` and its `replace` overrides from `go.mod`/`go.sum`; pass `task verify`, `task test:acceptance`, `task test:e2e`, `task smoke:surface:isolation`, and `task smoke:surface:preflight`.
- **Non-Goals:** Bumping `semengine` past `v0.1.0-alpha.15`; changing `internal/playersocket`; relaxing `deployment-config.ts` loopback or `/graphql` path checks; upstream `semengine` changes.

## Decisions

### D1. Loopback HTTP hosting and gateway discovery in `cmd/bellweather-surface-stack`
- **Option A (Recommended):** Compose `graph-query` and `graph-gateway` in one `SemEngine` `service.ComponentManager` (started `config.Manager`, resolved `Platform`, `nil` manager config, unified `semengine/natsclient.Client`, `nats:2.15.3-alpine` via `testcontainers-go`). Use the existing service-manager composition pattern in `internal/boot/components.go`. Discover the admitted component through the single-method `RegisterHTTPHandlers(string, *http.ServeMux)` interface the framework itself uses for gateways (`service/service_manager_http.go:280-284`). Require one match and mount it at `""` on an explicit loopback `http.Server` (`net.Listen("tcp", opts.graphAddr)`), proving it via a real `POST` to `/graphql`.
  - *Cost:* ~45 LOC in `cmd/bellweather-surface-stack/main.go`. *Blast radius:* `cmd/bellweather-surface-stack/`. *Forecloses:* Using `service.Manager`'s wildcard `HTTPPort` listener in the acceptance stack.
- **Option B:** Serve `graph-gateway` via `service.Manager` `HTTPPort` (`:<port>/graph-gateway/graphql`).
  - *Cost:* Breaks loopback-only binding and forces relaxing `deployment-config.ts:114` (`/graphql`) and `deployment-isolation`. *Forecloses:* Preserving strict `/graphql` + explicit loopback isolation.
- **Adopter seam:** `service.ComponentsImplementing[T]` takes `*service.Manager` (not `*service.ComponentManager`), and `graph-gateway` implements only `RegisterHTTPHandlers(string, *http.ServeMux)` (not `service.HTTPHandler`).

### D2. Strict `SemEngine` GraphQL connectivity, bounds, and predicate-aware triple validation
- **Option A (Recommended):**
  1. **Unfiltered `pathSearch` for map connectivity & readiness:** Replace `relationships` in `world-projection.ts` and `cmd/bellweather-surface-stack/graphql.go` with unfiltered `pathSearch(startEntity: $startEntity, direction: "outgoing", maxDepth: 1, maxNodes: 500) { entities { id depth } paths { from predicate to } truncated }` (omitting `predicates`). Validate every returned node and single-edge path for exact active-world scope and canonical `{ from, to, predicate }` before filtering `location.relation.connects-to` and verifying exact equality against `location.authoredConnections`. Omitting `predicates` preserves detection of unrelated out-of-scope indexed edges; `truncated: true` fails closed with `projection_capacity_exceeded`. Accept the two `SemEngine` `pathSearch` substrate reductions: (a) per-place distinct outgoing neighbor capacity drops from 999 to **499** (`maxNodes: 500` includes `startEntity`, so 499 neighbors pass and 500 fail closed as `truncated: true`), and (b) `pathSearch` returns one discovery edge per distinct neighbor (a shadowed `connects-to` still fails the `authoredConnections` parity check, while a parallel non-`connects-to` edge to an already-connected neighbor is not returned by `pathSearch`).
  2. **Omit unused `EntityPage.total`:** Select `entities { id triples { subject predicate object } } next_cursor` and enforce the existing cursor, byte, page, and aggregate entity bounds without selecting `total`. Fail closed (`invalid_upstream`) on top-level `extensions.damagedEntities > 0` or undeclared fields.
  3. **Declared-predicate triple validation and strict `{subject, predicate, object}` shape:** Select and accept only `subject`, `predicate`, and `object` on triples; reject extra keys (including `datatype`, `source`, `timestamp`, `confidence`, `context`). On map and exact-clock reads, scope every entity-valued world predicate identified by the vocabulary's `IsEntityReference` classification (`internal/vocabulary/world.go:164-195`), including `case.solution.method` and `case.solution.motive`. Apply location scope (`scope.locationPrefix`) to the three location references (`location.relation.connects-to`, `world.location.current`, `scene.location.current`) and world scope (`scope.basePrefix`) to the rest. Also scope the runtime player-to-turn (`player.turn.current`, `player.turn.resolved`) and turn-to-player/scene (`turn.action.player`, `turn.action.scene`) pointers. Validate known literal predicates (`world.entity.{kind,name,description}`, `geo.location.{latitude,longitude}`, configured clock predicate) by JSON type and domain bounds so a display name spelled like a 6-part ID stays valid text. Reserve the disclosed structural-only fallback (canonical predicate + primitive JSON value, stripped from the DTO) for genuinely unknown predicates.
  - *Cost:* Updates projection adapters, readiness probe, and web/Go test fixtures including 499/500 neighbor boundary tests, an unrelated out-of-scope indexed edge test, an out-of-world `world.location.current` on a character clock read, an out-of-world `case.solution.method`/`motive` on a case clock read, and an identifier-shaped display name test. *Blast radius:* `cmd/bellweather-surface-stack/graphql.go`, `web/src/lib/server/{world,clock}-projection*.ts`, `web/tests/{player-upstream,deployment-isolation/*}.mjs`. *Forecloses:* >499 distinct outgoing neighbors per place, parallel non-`connects-to` edges to an already-connected neighbor via `pathSearch`, and wire-level `@id` scope detection on genuinely unknown predicates without an upstream `SemEngine` addition.
- **Option B:** Defer `#8` and file upstream `SemEngine` asks for a paginated `relationships` GraphQL field (999+ edges / multi-edge) and `Triple.datatype`.
  - *Cost:* Blocks milestone completion and `semstreams` removal on upstream schema changes. *Forecloses:* Finishing `#8` on `v0.1.0-alpha.15`.
- **Adopter seam:** Clients omit `total` and `datatype`, select and accept only `subject`/`predicate`/`object` on triples (rejecting extra keys), use unfiltered `pathSearch` (`maxNodes: 500`, empty path for `startEntity` + one single-edge path per depth-1 neighbor), validate known predicates by declared meaning across map and clock reads, and fail closed on `truncated: true` or `extensions.damagedEntities > 0`.

### D3. Complete `github.com/c360studio/semstreams` removal and `go.mod` cleanup (approved Round 1)
- **Option A (Recommended):** Delete `github.com/c360studio/semstreams` and both `replace` directives (`go.mod:7,104-108`), clean `internal/ledger/purity_test.go:38-39`, update `world.EngineVersion`, and run `go mod tidy` pinning `semengine v0.1.0-alpha.15` (`#8#issuecomment-7552067674`).
  - *Cost:* Mechanical cleanup + Docker verification of `testcontainers-go v0.45.0`. *Blast radius:* `go.mod`, `go.sum`, `internal/ledger/purity_test.go`. *Forecloses:* Any `semstreams` import.
- **Option B:** Keep `replace` pins in `go.mod`.
  - *Cost:* Retains stale `// shortcut:` debt. *Forecloses:* Clean `go.mod`.
- **Adopter seam:** Zero `github.com/c360studio/semstreams` imports or module entries remain.

## Risks / Trade-offs

- **Unpinning `testcontainers-go` (`v0.40.0` → `v0.45.0`):** Verified by `task test:acceptance`, `task test:e2e`, and `task smoke:surface:preflight`.
- **Substrate bounds (`D2`):** Capacity (499 vs 999 neighbors), 1-edge-per-neighbor `pathSearch`, and unknown-predicate reference-scope without `datatype` are surfaced as explicit owner decisions in `proposal.md` and `specs/world-graph-projection/spec.md`.

## Migration Plan

1. Migrate `cmd/bellweather-surface-stack/{main,graphql,main_test}.go` (`D1`, `D2`).
2. Migrate `web/src/lib/server/{world,clock}-projection*.ts` and `web/tests/{player-upstream,deployment-isolation/*}.mjs` (`D2`).
3. Remove `semstreams` from `go.mod` + `internal/ledger/purity_test.go`, run `go mod tidy` (`D3`), run all verification gates + `task mutate:check`, and archive after review approval.

## Open Questions

- None beyond the explicit D1–D3 decisions above (`v0.1.0-alpha.15` pin `#8#issuecomment-7552067674` and greenfield zero-`semstreams` rulings already on record).

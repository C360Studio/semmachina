# SemEngine Cutover and Greenfield Deployment Runbook

This runbook governs greenfield deployment and verification of SemMachina on
`github.com/c360studio/semengine`. There are zero legacy `semstreams` worlds or runtime bridges:
initial deployment requires isolated fresh NATS `2.15.3` storage, and an existing `SemEngine`
deployment restarts against its own recorded storage.

Historical `SemStreams v1.0.0-beta.160` migration records and workstation evidence remain archived
untouched in [`docs/runbooks/semstreams-beta160-migration.md`](semstreams-beta160-migration.md) and
[`docs/migration-evidence/2026-08-12-semstreams-beta160-workstation.md`](../migration-evidence/2026-08-12-semstreams-beta160-workstation.md).

## Release contract

| Item | Required value |
| --- | --- |
| SemEngine module & tag | `github.com/c360studio/semengine v0.1.0-alpha.16` |
| `world.EngineVersion` | `v0.1.0-alpha.16` (`internal/world/compat.go`) |
| NATS server image | `nats:2.15.3-alpine` (`2.15.3`) |
| Entity ID grammar | ADR-102 six-part `{org}.{platform}.{world_ns}.{domain}.{type}.{local_id}` |
| Persona fragment store | World-scoped NATS KV bucket `PERSONAS_<world_ns>` |
| Persona dispatch store | World-scoped NATS KV bucket `PERSONA_DISPATCH_<world_ns>` (uniform 64-hex `sha256(taskID)` keys + `objectstore` spills) |
| Logical content storage instance | `objectstore` mapped to configured `content_bucket` |
| Adoption model | Greenfield initial deployment on fresh storage; durable restarts reuse recorded storage |

`go.mod`, `internal/world/compat.go`, `internal/testinfra/harness.go`, and
`cmd/bellweather-surface-stack/main.go` must agree on these pins.

## Preflight

1. Verify the pinned `SemEngine` version and confirm zero legacy `semstreams` dependencies remain:

   ```sh
   go list -m github.com/c360studio/semengine
   rg 'EngineVersion|nats:2\.15\.3' internal cmd
   git grep 'github.com/c360studio/semstreams' -- '*.go' go.mod go.sum
   ```

   `git grep` must return zero matches.

2. Record the target broker, NATS account, and storage volume identity before first boot (do not
   record credentials, NATS URLs containing credentials, or provider keys).
3. For an **initial greenfield deployment**, inspect the intended NATS `2.15.3` account without
   modifying it:

   ```sh
   nats stream ls
   nats kv ls
   nats object ls
   ```

   If unexpected retained state is present, stop before materialization and preserve that storage
   for investigation without deleting, reseeding, or interpreting it.
4. For an **existing deployment restart**, confirm the process points to its own recorded NATS
   `2.15.3` storage — preserving `PERSONA_DISPATCH_<world_ns>` alongside durable world state and
   in-flight queues — so world facts, dispatch reservations, and in-flight turn phases recover in
   place.
5. Run all token-free validation gates before supplying any model-provider credential.

## Runtime, graph, and surface contracts

- **Activation barriers:** The composition root validates the combined manifest once via
  `composition.Validate` and cross-barrier port checks before starting any barrier. `StepGraph` and
  `StepAgentic` run under `SemEngine` `ComponentManager`, while `StepRules` manages its admitted
  `rule-processor` barrier directly. Barriers start in dependency order and stop once in reverse
  order on failure or shutdown.
- **Readiness & metrics:** Graph readiness uses `GRAPH_STATUS`; rule readiness requires rule-barrier
  started state plus a newer `GRAPH_STATUS/rule.<pack_id>` entry (`state` ready, `Ready` true,
  `BootstrapComplete` true). Prometheus metrics use the `semengine_` namespace, including
  `semengine_<subsystem>_readiness` and `semengine_<subsystem>_staleness_seconds` (for example,
  `semengine_graph_ingest_staleness_seconds` and `semengine_graph_index_staleness_seconds`).
- **Bounded persona runtime:** SemMachina owns its in-process bounded persona runner consuming
  `agent.task.*` on `AGENT`, enforcing single-tool allowlists, immutable turn metadata, iteration
  caps, attributable spend events on `agent.spend.<role>`, and `LoopFailedEvent` publication before
  acknowledgement on failure or cap exhaustion. World-authored voice fragments live in
  `PERSONAS_<world_ns>`. Companion dispatch reservations live in `PERSONA_DISPATCH_<world_ns>`
  using uniform lowercase 64-hex `sha256(taskID)` keys with oversized responses and metadata spilled
  to `objectstore` (`persona_dispatch/<world_ns>/{resp,rec}/<sha256>`). Preserve
  `PERSONA_DISPATCH_<world_ns>` across ordinary merged-world restarts and preserve unexpected
  retained state for investigation without modification. Unmerged pre-Option-2 candidate buckets
  (plain, `enc_`, or `sha_` keys or KV `blob_` chunks) are unsupported: for a known pre-Option-2
  candidate world, stop new work and finish outstanding deliveries on the matching candidate build
  before retiring its bucket, or discard the disposable candidate world and start on fresh storage
  (never delete only `PERSONA_DISPATCH_<world_ns>` while retaining replayable tasks, which can cause
  a second provider POST).
- **Content storage:** Logical `objectstore` is registered once for trajectory evidence and
  SemMachina content references, mapped to the configured physical `content_bucket`.
- **World rules & projection writes:** Every production graph writer declares an explicit projection
  contract and group. World mechanics packs admit only `remove_triple`, `update_triple`, and
  `reconcile_predicates` (`add_triple`, `deny`, `publish`, `publish_agent`, `update_kv`,
  `lifecycle_*`, `cron`, and `deadline`/`on_deadline` are refused under reactive pacing). Native
  reads enforce `SemEngine` statement-metadata validation strictly with zero legacy backfill.
- **Creator surface & strict GraphQL:** `cmd/bellweather-surface-stack` composes `SemEngine`
  `graph-query` and `graph-gateway` on explicit loopback `/graphql` (`__schema` introspection
  returns HTTP 400). Web projections consume `ExactEntity`, `EntityPage { entities, next_cursor }`
  (omitting `total`, 200/page, <=10 pages, <1,000 entities, 2,048 triples/entity, 1 MiB/response),
  and unfiltered `pathSearch` (`outgoing`, `maxDepth: 1`, `maxNodes: 500`, <=499 distinct neighbors
  per place; `truncated: true` fails closed). Triples select and accept only `{ subject, predicate,
  object }`, and `extensions.damagedEntities > 0` fails closed.

## Token-free validation

Run from the repository root:

```sh
task verify
task default
task smoke:surface:preflight
```

- `task verify` runs the fast Docker-free Definition of Done gate (`ateam:doctor`, `lint`, `build`,
  `spec:check`, `test:unit`, `frontend:test`).
- `task default` runs the full CI gate, including `smoke:surface:isolation` (loopback and
  network-namespace isolation proof) and all five Docker real-infrastructure Go lanes against
  `nats:2.15.3-alpine` (`integration`, `pipeline`, `recovery`, `acceptance`, `e2e`) with zero-skip
  and union checks. Operators do not need to re-run `task smoke:surface:isolation` separately after
  `task default`.
- `task smoke:surface:preflight` boots the real local Bellweather stack and runs the action-free
  Playwright check without a model-provider key.

See [`docs/guides/testing.md`](../guides/testing.md) and
[`docs/runbooks/creator-surface.md`](creator-surface.md) for lane details and security boundaries.

## Deployment and failure handling

1. Start the instance against its verified fresh NATS `2.15.3` storage and confirm `GRAPH_STATUS`
   and `GRAPH_STATUS/rule.<pack_id>` readiness.
2. Confirm world import completes and the campaign import marker is written only after the world is
   queryable.
3. Verify an ordinary restart against the same recorded storage converges cleanly without
   re-importing the template.
4. On an initial deployment failure, stop the process, confirm reverse-order barrier shutdown, and
   preserve the failed storage for diagnosis rather than pointing a fresh deployment at retained
   state.

Paid Gemini smokes (`task smoke:gemini:bellweather`, `task smoke:gemini:surface`) remain separate
operator-authorized actions; see [`docs/runbooks/bellweather-gemini-smoke.md`](bellweather-gemini-smoke.md).

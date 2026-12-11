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

### Companion dispatch ObjectStore spill accounting and retention

`KVDispatchStore` (`internal/persona/dispatch.go`) keeps every `PERSONA_DISPATCH_<world_ns>` KV
entry at or below `512 KiB` (`dispatchInlineMaxBytes`) under uniform 64-hex `sha256(taskID)` keys
and spills oversized payloads to the manager-owned `SemEngine` `ObjectStore` (`content_bucket`)
using two world-scoped, content-addressed prefixes:

- **Oversized provider responses (`persona_dispatch/<world_ns>/resp/<sha256>`):** When a dispatch
  record carrying a provider response exceeds `512 KiB`, the raw bounded wire response (capped at
  `8 MiB` / `modelwire.MaxResponseBytes`) is written and acknowledged to `ObjectStore` before the
  KV write publishes `resp_ref` (`{key, sha256, bytes}`).
- **Oversized logical metadata records (`persona_dispatch/<world_ns>/rec/<sha256>`):** When the
  logical `DispatchRecord` JSON still exceeds `512 KiB` (for example, a broker-admissible large
  `TaskID` repeated across `TaskID`, `LoopID`, and `Spends`), the encoded metadata record (capped
  at `8 MiB` / `maxDispatchRecordBlobBytes`) is written and acknowledged to `ObjectStore` before
  the KV write publishes `{"record_ref": {key, sha256, bytes}}`. A single task with both an
  oversized response and oversized metadata writes one object under each prefix per phase update.

**Accounting and retention policy:**

- Count retained storage by unique object keys per world and prefix
  (`persona_dispatch/<world_ns>/resp/<sha256>` and `persona_dispatch/<world_ns>/rec/<sha256>`).
  Because objects are content-addressed by lowercase 64-hex SHA-256 within `<world_ns>`, identical
  payloads deduplicate to one object key across retries and sibling tasks, while each distinct
  oversized payload adds one retained object (`<= 8 MiB`).
- `DispatchBlobStore` exposes only `Put` and `Open`; runtime completion and CAS retries perform no
  object deletion. Unreferenced spill objects may remain retained in `ObjectStore` in two normal
  cases:
  1. **Losing CAS races or failed KV writes:** Because spill objects are `Put` before the atomic KV
     `Create` or CAS `Update`, a losing `ErrDispatchExists` / `ErrDispatchConflict` race or failed
     KV write *may* leave an unreferenced object (when its content digest is unique to the failed
     attempt). When a winning write or another live task in the same world shares that identical
     digest key, the object remains live and the failed write adds zero orphans. An object alone
     proves no durable outcome because recovery follows only live KV references.
  2. **Completed tasks:** Transitioning a dispatch record to `completed` clears inline/referenced
     response and spend state (or writes a new `rec/<sha256>` envelope) without deleting prior-phase
     `resp/<sha256>` or `rec/<sha256>` objects; those prior objects become unreferenced only if no
     other live dispatch record in the world still references the same digest key.
- **Liveness rule:** Determine whether any spill object is live across **all** live
  `PERSONA_DISPATCH_<world_ns>` KV records — including both direct KV `resp_ref` / `record_ref`
  pointers and transitive `resp_ref` pointers nested inside spilled `record_ref` metadata objects
  (`KV -> record_ref -> resp_ref`, matching `loadDispatchKVValue` in `internal/persona/dispatch.go`).
  Never treat a failed write or a top-level-only KV scan as proof that an object is safe to delete.
- Under the standalone instance-per-world MVP, oversized (`> 512 KiB`) spills are rare and
  retaining objects avoids delete-vs-replay races. Track whether prefix-scoped sweep/compaction GC
  over `persona_dispatch/<world_ns>/{resp,rec}/` (computing liveness from all live
  `PERSONA_DISPATCH_<world_ns>` records, including transitive `record_ref -> resp_ref` links) is
  needed if oversized companion responses or large task metadata become frequent enough to pressure
  `ObjectStore` storage budgets.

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

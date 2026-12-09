# Mystery Companion Hardening

Approved-by:

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- Post-import edits to a mystery's canonical solution or truth status are rejected at the substrate write boundary rather than guarded only in local game code.
- A companion's hint ladder resets only when a new piece of companion knowledge is durably committed at the expected graph revision, ignoring duplicate or stale deliveries.
- A crash during companion evaluation reuses the claimed initial model request rather than sending a second initial provider call for the same turn.

## Why

The archived mystery-companion acceptance proves the complete Bellweather path, secret-safe
projection, reusable companion behavior, deterministic hint progression, and logical redelivery
convergence. Three stronger guarantees remain tracked here: `SemEngine` write-seam protected-predicate
wiring, `SemEngine` `pkg/projection` conditional reconcile wiring, and durable dispatch fencing in
`SemMachina`'s persona layer — wired cleanly at existing boundaries without local substrate
workarounds.

## What Changes

- Reject graph-ingest and operator writes to canonical solution and truth-status predicates after
  import once substrate write-seam protection (formerly SemStreams #818) is wired on `SemEngine`.
- Reset a companion hint ladder once per newly committed companion knowledge grant using
  `SemEngine`'s revision-fenced conditional mutation (formerly SemStreams #851).
- Guarantee at most one initial companion provider call across process crashes using durable
  dispatch identity and idempotent publication (formerly SemStreams #807) in `SemMachina`'s
  persona layer.

## Capabilities

### Modified Capabilities

- `mystery-case`: extend package/import/rule/effect truth protection to graph-ingest and operator
  write surfaces.
- `companion-support`: add revision-safe knowledge-driven hint reset and crash-safe provider
  dispatch idempotency.

## Non-goals

- Reopen or rerun the completed Bellweather acceptance proof or its paid Gemini evidence.
- Add a SemMachina-local graph CAS, request ledger, or competing substrate workaround.
- Change hint selection, companion voice, initiative caps, or one-world-per-broker deployment.
- Claim these guarantees before the `SemMachina` wiring and integration tests pass.

## Classification

Blocked game-repo integration work over `SemEngine` write-seam/projection contracts and `SemMachina`'s
persona-dispatch layer.

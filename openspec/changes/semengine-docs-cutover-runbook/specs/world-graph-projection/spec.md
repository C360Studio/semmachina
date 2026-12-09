## MODIFIED Requirements

### Requirement: Upstream query gaps remain explicit deployment gates
The starter SHALL stay inside the local safety envelope: loopback/Unix-local reachability,
deployment-proven surface-only network policy, or authenticated proxy; full raw validation before a
closed DTO; bounded `SemEngine` pagination; no spatial query; and canonical relationship fields.
Production or scale claims SHALL remain gated by upstream substrate issues for
authentication/scope, selection minimization, prefix pagination, spatial scoping/pagination, and
relationship consistency.

#### Scenario: Starter constraints do not become production claims
- **WHEN** the starter passes inside the authorized-network, bounded, non-spatial, canonical adapter
  envelope
- **THEN** acceptance proves that bounded local journey only and does not declare the five upstream
  production/scale gaps resolved (historical SemStreams references: authentication/scope
  [#882](https://github.com/C360Studio/semstreams/issues/882), response selection minimization
  [#883](https://github.com/C360Studio/semstreams/issues/883), prefix pagination at larger scale
  [#884](https://github.com/C360Studio/semstreams/issues/884), spatial scoping/pagination
  [#885](https://github.com/C360Studio/semstreams/issues/885), and relationship schema/runtime
  consistency [#886](https://github.com/C360Studio/semstreams/issues/886))

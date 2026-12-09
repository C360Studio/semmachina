## MODIFIED Requirements

### Requirement: Upstream query gaps remain explicit deployment gates
The starter SHALL stay inside its local safety envelope: loopback/Unix-local reachability,
surface-only network policy, or authenticated proxy; full raw validation into a closed DTO;
bounded `SemEngine` pagination; no spatial query; and canonical relationship fields. Production
or scale claims SHALL remain gated on upstream substrate work (formerly SemStreams `#882`–`#886`:
auth/scope, field minimization, prefix/spatial pagination, relationship consistency).

#### Scenario: Starter constraints do not become production claims
- **WHEN** the starter passes inside the authorized-network, bounded, non-spatial, canonical adapter
  envelope
- **THEN** acceptance proves that bounded local journey only and does not declare the five upstream
  production/scale gaps resolved

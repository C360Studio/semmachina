## REMOVED Requirements

### Requirement: Beta.160 adoption uses isolated fresh storage
**Reason**: Superseded by greenfield `SemEngine v0.1.0-alpha.15` adoption on NATS `2.15.3` with zero legacy `semstreams` worlds or rollback bridges.
**Migration**: Provision isolated fresh NATS `2.15.3` storage for initial deployment per `docs/runbooks/semengine-cutover.md`; historical `beta.160` records remain archived in `docs/runbooks/semstreams-beta160-migration.md`.

## ADDED Requirements

### Requirement: SemEngine adoption uses isolated fresh storage
For initial greenfield deployment, SemMachina SHALL verify the intended NATS `2.15.3` storage is
fresh. If it contains unexpected state, startup SHALL stop before materialization and preserve it
for investigation. Restart an existing deployment against its own recorded storage.

#### Scenario: Unexpected state blocks initial greenfield deployment
- **WHEN** initial deployment preflight discovers unexpected state on the intended NATS `2.15.3`
  storage
- **THEN** startup stops before materialization and preserves the storage for investigation without
  deleting, reseeding, or interpreting it

#### Scenario: Existing deployment restarts against its own recorded storage
- **WHEN** an existing `SemEngine` deployment restarts after shutdown or a crash
- **THEN** it restarts against its own recorded NATS `2.15.3` storage so durable world and turn
  state recover in place

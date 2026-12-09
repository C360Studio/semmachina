## REMOVED Requirements

### Requirement: Beta.160 adoption uses isolated fresh storage
**Reason**: Superseded by greenfield `SemEngine v0.1.0-alpha.15` adoption on NATS `2.15.3` with zero legacy `semstreams` worlds or rollback bridges.
**Migration**: Provision isolated fresh NATS `2.15.3` storage per `docs/runbooks/semengine-cutover.md`; historical `beta.160` records remain archived in `docs/runbooks/semstreams-beta160-migration.md`.

## ADDED Requirements

### Requirement: SemEngine adoption uses isolated fresh storage
SemMachina SHALL start `SemEngine v0.1.0-alpha.15` only against newly provisioned NATS `2.15.3`
storage whose identity is recorded independently from any prior environment. Discovery of retained
state on the intended NATS storage SHALL stop adoption without deleting, reseeding, or interpreting
that state.

#### Scenario: Retained state blocks SemEngine adoption
- **WHEN** preflight discovers retained deployed state on the intended NATS `2.15.3` storage
- **THEN** startup stops before materialization, and the operator opens a separate owner-reviewed
  migration or recovery design instead of wiping or converting the state

#### Scenario: Failed deployment stops cleanly without reusing legacy storage
- **WHEN** a `SemEngine` deployment fails before or after startup
- **THEN** teardown stops barriers in reverse dependency order and retains the failed storage for
  diagnosis rather than pointing `SemEngine` at any other environment's storage

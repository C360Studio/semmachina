## ADDED Requirements

### Requirement: Campaign ledger consumer bounds broker redeliveries
The durable campaign-ledger consumer on `TURN_STAGES` SHALL configure `MaxDeliver` to `10` total
deliveries rather than unlimited redeliveries (`0`), including updating an existing durable when
rebound, so a permanently failing archival delivery does not redeliver indefinitely.

#### Scenario: Failing ledger delivery stops at ten total deliveries
- **WHEN** a resolved-turn delivery on `TURN_STAGES` (on a fresh or rebound pre-existing durable)
  repeatedly receives a negative acknowledgement without being acknowledged
- **THEN** JetStream stops redelivering after 10 total deliveries rather than looping forever

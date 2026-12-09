## ADDED Requirements

### Requirement: Campaign ledger consumer bounds broker redeliveries
The durable campaign-ledger consumer on `TURN_STAGES` SHALL configure a positive `MaxDeliver`
ceiling (default `10`) rather than unlimited redeliveries (`0`), so a permanently failing archival
delivery does not redeliver indefinitely while transient failures remain retried across multiple
attempts.

#### Scenario: Failing ledger delivery stops at MaxDeliver
- **WHEN** a resolved-turn delivery on `TURN_STAGES` repeatedly returns a retryable error from the
  ledger consumer without being acknowledged
- **THEN** JetStream stops redelivering after `MaxDeliver` attempts rather than looping forever

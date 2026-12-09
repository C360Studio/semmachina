## MODIFIED Requirements

### Requirement: Authored location geometry is optional and canonical
A location MAY declare the canonical `geo.location.latitude` and `geo.location.longitude`
predicates as a pair of finite numeric literals. Latitude SHALL be within [-90, 90] and longitude
within [-180, 180]. Either predicate on a non-location, only half the pair, or a non-finite or
out-of-range value SHALL fail package validation. Locations without geometry SHALL remain valid.

#### Scenario: Authored point geometry survives import
- **WHEN** a location declares an in-range latitude/longitude pair
- **THEN** both canonical predicates materialize unchanged and are available to `SemEngine` spatial
  indexing without a SemMachina alias

#### Scenario: Topology does not require coordinates
- **WHEN** a location declares connections but no latitude or longitude
- **THEN** the package loads and the authored topology remains the complete place contract

#### Scenario: Partial or invalid geometry is refused
- **WHEN** a location declares one coordinate without the other, a non-finite value, or an
  out-of-range latitude or longitude
- **THEN** package validation fails before any entity is materialized

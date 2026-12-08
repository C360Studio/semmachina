## MODIFIED Requirements

### Requirement: World rules may not author the turn loop, dispatch personas, or write engine state
World rules SHALL be preflighted with `SemEngine` `rule.DecodeDefinition` and `rule.Load` before
materialization. Conditions, `when` guards, and actions across `on_enter`, `on_exit`,
`while_true`, `on_recovery`, `on_deadline`, and `actions` SHALL NOT touch reserved engine state,
use `type: "cron"` or wall-clock `deadline`/`on_deadline` under reactive pacing, use unassigned or
retired actions, exceed `max_iterations` 1–4, or escape the narrowed instance.

#### Scenario: Reserved engine state is refused
- **WHEN** a package rule condition, per-action guard, or graph mutation (including inside
  `on_deadline`) reads or writes a reserved turn, campaign provenance, player gate, protected
  truth, or lifecycle predicate
- **THEN** package loading fails before materialization and names the rule, position, and boundary

#### Scenario: Wall-clock deadlines and cron rules are refused in world packs
- **WHEN** an untrusted world mechanics pack declares `type: "cron"` or a wall-clock `deadline` /
  `on_deadline` trigger under reactive pacing
- **THEN** package loading and boot preflight refuse the pack before startup, naming the rule and
  reactive-pacing boundary

#### Scenario: Unassigned action capabilities are refused categorically
- **WHEN** a package rule uses `publish`, `update_kv`, `lifecycle_*`, or any non-built-in or
  retired action (`publish_agent`, `approve`, `deny`) regardless of subject or bucket
- **THEN** package loading fails before materialization

#### Scenario: Every admitted action has a package iteration ceiling
- **WHEN** an admitted action omits `max_iterations` while the upstream default is three, or declares
  a value from 1 through 4
- **THEN** it passes the action-bound check, while explicit zero, a value above 4, or an upstream
  default outside the package ceiling is refused

#### Scenario: Graph mutations remain in the selected instance
- **WHEN** a graph action (`remove_triple`, `update_triple`, or `reconcile_predicates` rewritten
  in `Action.Body` and re-decoded at boot; `add_triple` refused at boot) targets the narrowed
  entity via omitted subject or `$entity.id` with literal predicates and safe values
- **THEN** the action passes the identity boundary, while a foreign ID or unprovable substitution is
  refused before startup

#### Scenario: The campaign clock stays world content
- **WHEN** a package rule reads a campaign clock predicate outside the reserved campaign namespaces
- **THEN** it passes the engine-state boundary because world time and deadline reactions are world
  content

#### Scenario: A world reaction loads
- **WHEN** a package rule matches an authorable world fact and uses bounded graph actions with safe
  same-instance references or scalar literals
- **THEN** the package loads because the reaction remains inside the world's assigned authority

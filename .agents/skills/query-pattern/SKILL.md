---
name: query-pattern
description: Choose the right query access pattern (GraphQL, persona tools, NATS Direct) for a use case. Use when designing query APIs, adding new access points, or choosing between gateway types.
argument-hint: [access scenario or caller description]
---

# Query Access Pattern Selection (SemMachina)

## What is the access scenario?

$ARGUMENTS

## Three Access Patterns

| Pattern | Best For | Key Property |
|---------|----------|-------------|
| **GraphQL** | External apps, dashboards, data exploration | SemEngine `gateway/graph-gateway`: read-only, schema-validated, field selection, no introspection |
| **Persona tools** | Agentic personas (LLMs) | SemMachina-owned bounded tools over NATS verbs; schema-validated, attributable (M2, M7) |
| **NATS Direct** | Internal services, low-latency paths | `graph.query.*` verbs from `graph-query`; no gateway overhead |

SemEngine ships no MCP gateway or agentic runtime (Tier 2 reserved; ADR-001). A persona reads the graph
only through tools SemMachina registers, which call the same NATS verbs.

## Quick Decision

```
Who is calling?

  External app / web frontend   --> GraphQL (graph-gateway)
  Agentic persona               --> Persona tool over NATS Direct
  Internal service              --> NATS Direct
  Multiple caller types         --> Combine patterns (see below)
```

## Game-flavored cases

| Caller | Pattern | Notes |
|--------|---------|-------|
| Personas retrieving scene context (context assembler) | NATS Direct (`entity`, `relationships`, `mergedSearch`) | Internal, latency-sensitive, per-turn; 1-hop reads plus a bounded search lane |
| Player client (actions in, narration out) | WebSocket components | Not a query path — player I/O is evented |
| GM / debug dashboard ("what does the world believe?") | GraphQL | Exploration, field selection |
| Legends-mode queries ("what happened in the northern valley?") | NATS Direct `mergedSearch` / `globalSearch` | Theme-spanning; the hard retrieval path (#14 measures it) |
| Writer-loop batch replay | NATS Direct + ObjectStore reads | Offline consumer over event log + trajectories |

## Decision Matrix

| Factor | GraphQL | Persona tools | NATS Direct |
|--------|---------|-----|-------------|
| Latency | Higher (HTTP) | NATS plus model turn | Lowest (direct) |
| Schema control | Strong (SDL) | Strong (tool schemas) | Per-component |
| Auditability | Good (query logs) | Excellent (tool call audit) | Manual |
| Field selection | Yes (client picks fields) | Yes (tool parameters) | No (full response) |
| External access | Yes | No (personas only) | No (internal only) |
| Discovery | Read the shipped `schema.graphql`; introspection (`__schema`, `__type`) is refused with HTTP 400, only `__typename` is served | Tool list enumeration | Verb handlers in `graph-query` `query.go` |
| Text search | Not in the schema (root fields: `entity`, `entitiesByPrefix`, `entitiesByPredicate`, `pathSearch`) | Via the verbs its tools call | `localSearch`, `globalSearch`, `mergedSearch` |

## Key Points

- All three patterns read from the same `ENTITY_STATES` graph and are eventually consistent.
- Retrieval tiers: Tier 0 is `graph-lexical` BM25 plus `graph-clustering` communities derived from entity-ID
  prefix groups (no LLM community summaries at Tier 0/1). Tier 1 adds `graph-embedding`, and `mergedSearch`
  fuses the BM25 and embedding lists by reciprocal rank, answering the BM25 list alone when embeddings fail.
- Scope every search by world namespace and audience eligibility before ranking, so exact keyword hits never
  leak secret truth (epistemic gate).

## Search vs traversal

| Pattern | Use When | Returns |
|---------|----------|---------|
| **Search** (`localSearch`, `mergedSearch`, `globalSearch`) | Discovery, compendium lookup, off-screen recall | Ranked entity IDs (`globalSearch` also hydrates them) |
| **Traversal** (`pathSearch`, `relationships`) | Impact analysis, "what's connected to this?" | Bounded traversal from a known entity |

Verify verbs in `$(go env GOMODCACHE)/github.com/c360studio/semengine@<pinned>/processor/graph-query` and
`gateway/graph-gateway/schema.graphql`. SemStreams' GraphRAG/PathRAG concept docs are historical background.

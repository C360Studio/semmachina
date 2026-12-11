# SemMachina

A fiction-first AI RPG built framework-native on
[SemEngine](https://github.com/C360Studio/semengine).

Narrative positioning dictates mechanics (PbtA-style); SemEngine is the
connective tissue between the LLM storyteller and authoritative game state. The
world has a truth independent of any story told about it — narrative drift
becomes detectable and correctable because narration can be diffed against the
graph. Secondary product: the chronicler/writer loop — a running prose
collection during play, replayable into long-form manuscript.

**Status:** Stage 3, the template/place proof, the minimal creator surface, and the SemEngine
substrate cutover are complete. The repository targets SemEngine `v0.1.0-alpha.16` on NATS `2.15.3`
and contains a bootable turn-loop engine, durable world import and restart gates, mystery and
companion proofs, and one immutable world package that can select different bounded voice and
mechanics overlays while engine sequencing remains fixed. The creator surface adds a one-world,
one-player SvelteKit session over the existing player and strict GraphQL contracts.

The MVP deployment boundary is one active world and experience per process/broker. World-authored
persona fragments live in world-scoped NATS KV buckets (`PERSONAS_<world_ns>`), isolating voice
fragments per world namespace while keeping the supported MVP deployment at one active world per
process/broker.

## Start here

| Document | What it holds |
|---|---|
| [`Founding proposal`](docs/proposals/fiction-first-rpg.md) | Idea review and engine decomposition |
| [`Federation roadmap`](docs/proposals/living-world-federation-roadmap.md) | Hypothetical zone and handoff proof |
| [`World authoring guide`](docs/guides/world-authoring.md) | Packages, overlays, places, rules, and migration |
| [`Testing guide`](docs/guides/testing.md) | Test tiers, harness rules, anti-omission gates, and commands |
| [`Gemini smoke runbook`](docs/runbooks/bellweather-gemini-smoke.md) | Operator-only paid smoke |
| [`SemEngine cutover`](docs/runbooks/semengine-cutover.md) | Greenfield deployment and verification checklist |
| [`openspec/project.md`](openspec/project.md) | Purpose, product boundary (game repo vs engine asks), conventions |
| [`CLAUDE.md`](CLAUDE.md) | Working context for AI-assisted development |

## Try the Bellweather player surface

This is a local launcher for the actual Go, SvelteKit, NATS `2.15.3`, SemEngine, and GraphQL stack. It
starts one Bellweather world for one player by default (and accepts `--world` / `--config` for other
world packages such as `fixtures/worlds/starter`). The browser opens headed on `/play`, signs in with
a fresh ephemeral passphrase, waits for the world and action controls, and then hands control to you;
it does not submit an action during bootstrap.

Prerequisites are Docker, Go 1.26+, Node/npm, installed web dependencies (`task frontend:install`),
and the repository's Playwright browser (`task frontend:install:browsers`). To check prerequisites
without any API key or provider spend:

```sh
task play -- --check
```

To verify startup, `/play`, login, map, clock, sign-out, and teardown through the action-free
real-stack preflight (without submitting an action or calling a model provider):

```sh
task smoke:surface:preflight
```

The latest token-free `SemEngine v0.1.0-alpha.16` workstation readiness rehearsal (`task play -- --check`,
action-free `task smoke:surface:preflight`, and `task default`) is recorded at
[`docs/smoke-results/2026-12-10-bellweather-semengine-starter-readiness.md`](docs/smoke-results/2026-12-10-bellweather-semengine-starter-readiness.md).
Paid Gemini browser acceptance (`SEMMACHINA_PAID_SMOKE=1 task smoke:gemini:surface`) remains a
separate operator-authorized run.

For guided interactive play (no shell exports required): copy `.env.example` to gitignored `.env`,
restrict its permissions with `chmod 600 .env`, add your provider key (such as `GEMINI_API_KEY`),
and run:

```sh
task play
```

`task play` checks prerequisites up front, guides `.env` setup if credentials are missing, asks for
explicit per-session `yes` confirmation before any paid turn can execute, opens `/play`, and cleans
up every local process when you close the browser or press Ctrl-C. To launch a different world
package, pass `--world` and `--config` (for example
`task play -- --world fixtures/worlds/starter --config configs/instance.gemini36-flash.example.json`).

For non-interactive operator demos with explicit shell opt-in:

```sh
SEMMACHINA_PAID_SMOKE=1 task demo:surface
```

Each action you submit may incur model provider API charges. Close the browser or press Ctrl-C in the
terminal to stop the session and clean up its local processes.

What this demo contains:

- Graph-backed world and turn state through the real local stack.
- Gemini 3.5 Flash-Lite calls only after you submit an action.
- Bounded turn and persona execution.
- Structured, conditional companion decisions and hints; the companion does not speak on every
  action.

Keep the limits in view:

- This is a self-signed local demo, not production deployment or security proof.
- It is not a finished game, an authoring UI, or a multi-world host.
- Model output is nondeterministic, and an action can fail.
- Graph-backed state makes narrative drift inspectable; it does not make drift impossible.
- Turn and persona work is bounded, but there is no session-wide spend cap. The presenter controls
  how many paid actions are submitted.

See the [creator-surface operations runbook](docs/runbooks/creator-surface.md) for configuration,
security boundaries, preflight, paid acceptance, and troubleshooting.

## Development

Go 1.26+. Spec-driven: non-trivial work starts with an OpenSpec change
(`/opsx:new` in Claude Code, or `openspec` CLI) — proposal + tasks + spec deltas
before code.

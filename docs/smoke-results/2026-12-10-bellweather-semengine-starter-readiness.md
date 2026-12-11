# Bellweather SemEngine Starter Readiness Rehearsal — 2026-12-10

## Result

**Passed.** Token-free workstation readiness rehearsal completed on `SemEngine v0.1.0-alpha.16`
(NATS `2.15.3-alpine`) at candidate revision `806ddfdf773b0ed7ae16f9591b7c99444c7bce15` with zero
provider credentials and zero API spend.

Commands executed on the workstation (`darwin`, Go 1.26, Docker Desktop, Node/npm, Playwright
Chromium) at `806ddfdf773b0ed7ae16f9591b7c99444c7bce15`:

```sh
task play -- --check
task smoke:surface:preflight
task default
```

This record is separate from the historical paid
[2026-08-03 Bellweather Flash-Lite surface acceptance](2026-08-03-bellweather-flash-lite-surface.md).
Paid Gemini browser acceptance (`SEMMACHINA_PAID_SMOKE=1 task smoke:gemini:surface`) remains a
separate, explicitly operator-authorized run and was not executed for this rehearsal.

## Rehearsal outcomes

### 1. Prerequisite check (`task play -- --check`)

Exited `0` with all six workstation checks green:

```text
[ok] posix: POSIX host (darwin)
[ok] docker: Docker daemon reachable
[ok] go: Go 1.26
[ok] web_deps: npm and web/node_modules installed
[ok] playwright: Playwright browser executable(s) ready (chromium, chromium-headless-shell)
[ok] ports: Loopback ports 4173, 4181, 43101, 43102, 43103 are free
```

### 2. Action-free real-stack preflight (`task smoke:surface:preflight`)

Exited `0` in `28s` with no provider key and no player action submitted:

- `web/tests/prove-gateway-warmup.mjs` passed:
  `OK: real SemEngine graph-gateway to /api/world warmup 503 and permanent 502 classification`.
- `web/tests/run-bellweather-surface.mjs --preflight` built the SvelteKit adapter-node surface,
  booted a fresh Bellweather engine on `SemEngine v0.1.0-alpha.16` and `nats:2.15.3-alpine`,
  verified unauthenticated projection refusal (`401`), `/play` login, schematic map, unconfigured
  clock state, latest-result retrieval, and sign-out (`1 passed` in `1.2s`).

Closed checkpoints reached in order:

```text
runner_started
build_complete
stack_ready
diagnostic_ready
surface_ready
proxy_ready
browser_tests_started
unauthorized_world_verified
surface_document_loaded
login_submitted
login_http_verified
action_controls_visible
schematic_world_visible
clock_visible
pre_action_ready
retrieval_sent
retrieval_answered
browser_tests_complete
```

### 3. Full CI gate (`task default`)

Exited `0` in `11m32s` at candidate revision `806ddfdf773b0ed7ae16f9591b7c99444c7bce15`, counting
directly toward issue `#12`'s gate at the same revision:

- `ateam:doctor`: passed (`v0.4.16`, `0` violations).
- `lint`: `go vet ./...`, `go vet -tags=integration,acceptance,e2e ./...`, `gofmt`, pinned
  `revive 1.15.0` (+ self-checks), skip-gate fixtures, test-tier validator (`32` classified test
  files), test-union fixtures, `frontend:lint`, and `frontend:check` all passed.
- `build`: Go build, `linux/amd64` cross-compile, and `frontend:build` all passed.
- `smoke:surface:isolation:run`: `runtime loopback listener`, `edge isolation`, `sibling isolation`,
  and `surface deployment isolation` all passed.
- `spec:check`: OpenSpec `1.7.0` strict validation passed (`21/21` items) and
  `ateam state spec-check` passed.
- `test:all-tags`: `3671` test outcomes across `34` packages, `0` skipped (floor `1500`),
  including all Docker real-infrastructure Go lanes, `TestE2E_BellweatherMysteryCompanionAcceptance`,
  protected mystery predicate real-ingest contract proof (upstream write-seam enforcement tracked in
  `C360Studio/semengine#938`), single-source revision-fenced companion hint reconciliation (birth
  `companion.bond.hint-level` projected under `companion-hint-ladder`, lifetime `world-import`
  compatibility for already-materialized base worlds, one atomic `ReconcileAt` RPC per transition,
  `MutationCommitUnknown` resident outcome verification, strictly read-only `ValidateBond`, >256
  holder lookup prefix pagination, and mixed-source/duplicate rejection), and durable KV companion
  dispatch fencing (`PERSONA_DISPATCH_<world_ns>` with uniform 64-hex `sha256(taskID)` keys,
  lease-bounded sends, bounded `CallErr`, and manager-owned SemEngine `ObjectStore` spill under
  `persona_dispatch/<world_ns>/{resp,rec}/<sha256>` for >512 KiB responses up to
  `modelwire.MaxResponseBytes = 8 MiB` including 4 MiB literal `<`/`>`/`&` multi-tool-call
  responses preserving exact dispatch order and original usage across restart as well as
  broker-admissible >260 KiB `TaskID` metadata records, strict spend-envelope attribution
  validation, definitive `ObjectStore` open/stream corruption (`ErrDispatchCorrupt`) vs transient
  retryable error classification across both spill forms, and alternate-role restart conflict
  refusal).
- `frontend:test`: `699/699` server unit tests (`24` files), `36/36` browser component tests
  (`5` files), and `12/12` Playwright E2E tests passed.

## Secret boundary and teardown

- No provider key, creator credential, player Bearer token, cookie, CSRF proof, prompt, response
  body, or billing/cost detail was supplied, printed, or recorded.
- Post-run `task play -- --check` confirmed all five loopback ports (`4173`, `4181`, `43101`,
  `43102`, `43103`) free after managed teardown.
- `docker ps -a` showed zero remaining `nats:2.15.3-alpine` or `ryuk` rehearsal containers after
  teardown.

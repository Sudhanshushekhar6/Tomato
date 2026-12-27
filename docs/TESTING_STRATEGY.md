# Verification strategy

These are planned tests, not results. [Phases](IMPLEMENTATION_PLAN.md) define when each becomes required. Use Go table tests and httptest for handlers, real PostgreSQL and Redis for transaction and stream semantics, and an HTTP client through actual ingress for delivery evidence. Fake only external providers and controllable clocks where appropriate. Each integration run owns isolated database/schema, stream group and Redis namespace. Use unique IDs, seeded coordinates, cleanup scoped to that run and bounded eventual assertions.

## Repeatable checks

GitHub Actions on pull requests and main runs formatting checks, go vet ./..., go test ./..., go test -race ./..., then go test -tags=integration -count=1 ./... against pinned services. Build the image and smoke Compose. Repeat hot race tests with independent pools and at least two worker instances. Run full 120s scenarios on a scheduled or manual isolated workflow and before release. Archive redacted summaries, seeds and dependency versions. Never pass real provider secrets to untrusted branches.

### HTTP, identity and storage

For P1, run the [isolated suite](../README.md#verification). Test-only routes check role and ownership policies. The flag-gated fixture hook provisions actors for later phases. Exercise partial seeding with an invalid Redis seen key in the test namespace and verify both disabled SQL identities and removal of GEO members. For the DB1 restore drill, use a full custom-format dump of the disposable populated database, restore into a new empty database, then compare migration, actor and slot counts. Never restore over the source.

| ID | Automated cases and oracle |
|---|---|
| API1 | Compare Gin route inventory and OpenAPI to [contract](API_DESIGN.md). Check /docs asset isolation in both modes and run the [browser smoke](#browser-smoke). Execute exact evaluator JSON fixtures with varied counts, zero arrays, capacity 2, tokens and raw signature header. Assert exact actor and offers key sets without wrappers, mandatory Order fields and types, flag-off 404, validation errors and common error shape |
| AUTH1 | Matrix of four roles against every route, foreign order, nested rider/offer mismatch and cross-customer SSE/support. Exercise wrong key/algorithm, expiry, issuer, audience, disabled identity and version revocation. Check no mutation or leaked object on failure |
| DB1 | Apply migrations twice via runner, upgrade previous schema and restore a disposable backup. Directly violate FK, total, amount, state, accepted deadline, unique key, live slot and historical acceptance constraints. Assert rejection and rollback. Inspect query plans on populated fixtures |
| ORD1 | Race 50 identical creates with one customer/key, assert one order, one initial event and identical 201 results. Replay after state change. Change body for 409, change principal for separate order. Force rollback between claim and insert and retry |
| ORD2 | Cross-product current/target states and permitted actors, including unpaid and unassigned guards, repeated requests and every cancellation edge. Verify terminal immutability, event versions, payment review, work invalidation and slot release |
| PAY1 | Sign fixed raw bytes using an independent test helper. Verify exact body accepted and whitespace alteration, wrong secret, invalid hex, duplicate timestamp, missing header, stale/future timestamps, wrong type and amount rejected. Test skew boundaries |
| PAY2 | Concurrently deliver identical, re-signed, reused-ID/different-order and new-ID/same-order successes. Assert one payment/event, replay conflicts and no premature acceptance. Race payment with cancellation and verify review flag |

For P2 the tagged HTTP suite injects constraint failures in its private schema, races creates, payments, READY and cancellations, and checks history and outbox generations. The test signer reads PAYMENT_WEBHOOK_SECRET from the environment. Use the [evaluation setting](API_DESIGN.md#post-apipaymentswebhook) only for isolated assessment runs.

### Presence, contention and fault injection

| ID | Automated cases and oracle |
|---|---|
| LOC1 | Known coordinates including longitude/latitude reversal, invalid values, tied distances, radius boundary, moved rider and busy nearest riders. Assert next eligible rider is found and latest position replaces previous |
| LOC2 | Check 59,999 and 60,000 ms ages with deterministic freshness unit tests. Seed real Redis seen scores around threshold with timing margin. Race cleanup and ping. Test missing GEO/seen, restart, fresh recovery and sustained 20 pings/s without SQL position writes |
| DSP1 | Deliver one generation to multiple workers simultaneously. Race repeated acceptance, stale offers and competing owners. Assert exactly one historical winner, one assignment event and no second live hold |
| DSP2 | Synchronize many READY orders on one rider with capacity 1 then 2. Hold offers open, accept, pick up, deliver and cancel. Assert slot counts after every barrier. Verify waiting orders make progress on release |
| DSP3 | Test just before, at and after deadline. Hold the order lock until after expiry while acceptance waits. Disable sweeper temporarily. Verify late 409, no assignment, invisible expired offers and eventual selection of next rider. Race sweep and accept |
| DSP4 | Exercise empty supply, full capacity, offline candidates, all tried and retry backoff. Introduce a new rider. Race cancellation against accept and pickup. Verify no resurrection, correct release and matching recovery |
| REC1 | Roll back READY before commit, then stop relay before XADD and after XADD before recording publication. Assert no phantom dispatch and eventual single reservation after duplicate delivery |
| REC2 | Kill consumer before transaction commit and after commit before XACK. Reclaim idle entries and restart multiple workers. Remove stream in disposable Redis, restore pings, verify group recreation, durable republish and no duplicate effects |
| REC3 | Stop Redis, simulate lock timeout and lost commit response, drop a scheduled wakeup and inject malformed work. Verify retry, reconciliation, quarantine, alerts and operator replay without a tight loop or stranded valid work |

Use test barriers or a second SQL connection holding a known lock to force contention. Use real PostgreSQL time for end-to-end expiry. Set fixture issue times relative to database time while preserving the exact 30-second interval. Include a real 30-second smoke. Never add public time manipulation endpoints. Go's race detector covers memory races. Database invariants need separate multi-connection tests.

The P3 load test schedules 300 requests across 100 riders, one rider every 50 ms, returning to each rider every five seconds. It exercises JWT, SQL identity checks, Gin and Redis through httptest. Test-only triggers reject writes to actors and riders during ingestion. This measures handler latency separately from the dispatch profiles.

### Tracking, support and operations

P6 uses a scripted planner for real order reads, plus a local TLS endpoint for the HTTP provider protocol. These tests require no live AI credentials. Follow the [provider smoke procedure](../README.md#ask-about-an-order) separately with an approved provider and synthetic data.

| ID | Automated cases and oracle |
|---|---|
| SSE1 | Read flushed frames over real HTTP. Check initial snapshot, rider motion, status sequence, heartbeat, reconnect with Last-Event-ID across replicas, stale cursor reset, latest sample and terminal close |
| SSE2 | Disconnect during snapshot, block reads, revoke token, expire JWT and lose Redis. Verify bounded buffers, no leaked goroutines, credential enforcement, no other customer's coordinates and offline indication |
| ETA1 | Fixed geometry and time test remaining legs, rounding, movement closer/farther, pickup handoff, stale GPS, absent assignment, cancellation and actual delivery time. Assert nonnegative estimates and no fabricated position |
| AI1 | Seed actual order histories across stages. Ask both required questions with a scripted provider requesting tools. Assert calls executed with scoped IDs and returned status, ETA and classified evidence match storage. Run a configured-provider smoke on isolated fixtures before release |
| AI2 | Inject invented status, cross-tenant tool argument, malicious question, unknown intent, malformed response, timeout and storage outage. Assert deterministic fallback, UNKNOWN on insufficient evidence, no unauthorized read/write or ungrounded claim |
| ENG1 | Build from clean checkout, check migrations, Compose startup, configuration errors, /livez, /readyz, OpenAPI, CI gates and graceful shutdown |
| ENG2 | Exercise dependency outages, pool pressure, backlog and recovery. Verify readiness, bounded retries, metrics, log correlation and redaction of test canaries |
| ENG3 | External smoke against approved deployment with environment-injected test secret and synthetic actors. Execute signed checkout to delivery, replay, tracking, support and enabled bonus. Check public repository access and creation timestamp against supplied unlock time where available. Record owner verification for missing metadata |
| RATE1 | Burst one principal over budget across replicas, assert 429 and Retry-After, refill, independent principal success and no throttling of legitimate workloads |
| BAT1 | Two compatible orders produce one two-drop route. Reject excessive detour or third stop, race pickup/cancellation, recompute ETA and assert privacy and capacity |
| SUR1 | Generate hot and cold zones, verify threshold/hysteresis, radius expansion only after local exhaustion, fairness, default fallback and no capacity or distance-order violation |

### P4 execution

Run the race-enabled integration suite with a disposable database and Redis. The [worker tests](../internal/dispatch/dispatch_integration_test.go) use real row locks and deadlines. [Recovery cases](../internal/dispatch/recovery_integration_test.go) stop at the publication and acknowledgment boundaries, age abandoned entries with XCLAIM IDLE and invoke the production XAUTOCLAIM path. They inject SQL faults only in a dedicated schema. [HTTP tests](../internal/httpapi/offers_integration_test.go) run two dispatch services with independent SQL pools. Repeat critical cases with `go test -race -tags=integration -count=3 -run 'Test(DSP|REC)' ./internal/dispatch ./internal/httpapi`.

The [P4 profiles](../internal/httpapi/dispatch_load_test.go) are opt-in with the integration and dispatchload tags. They exercise the real Gin handlers and stores using httptest. A 100-rider fleet polls every half second and sends moving positions every five seconds. The 300-order pacing interval is 400 ms, the 200-order interval is 50 ms, and the burst releases 300 jobs simultaneously with at most ten concurrent checkout flows. Ten customers share a restaurant. Each rider has two slots. The test queries history every three seconds and at drain, checking live holds, overlap, historical acceptance, payment, matching rider events, deadlines and stranded READY work. Percentiles use database event time from READY to first offer and acceptance. The checkout window and the final drain are reported separately. Since P5, every tenth order uses a local HTTP stream from placement through delivery. The profile validates contiguous versions and reports mean server-side event age at flush. Public ingress is excluded. P7 adds the standalone driver described below.

## Simulator and concurrency evidence

Use [the P7 runner](SIMULATOR.md) on fresh stores for each repetition. The [read-only audit](../cmd/simulator/audit.sql) has a negative fixture that verifies detection of an unpaid, stranded READY order without history. [RATE1](../internal/httpapi/limits_integration_test.go) shares a namespace across independent application routers and Redis clients. It verifies admission, isolation, 429, refill and degraded behavior. The [stream admission test](../internal/tracking/tracking_test.go) fills all local slots and verifies reuse on disconnect. [Measurements](PERFORMANCE.md) include unsuccessful trials and separate assignment and delivery windows.

| ID | Profile | Driver behavior |
|---|---|---|
| SIM1 | G2, 100 moving riders and 200 orders | Reproducible seeded routes and five-second pings. Finish lifecycle and report results |
| LOAD1 | Rubric, 100 riders and 300 orders in 120 seconds | Drive 2.5 creations/s on average plus a separate synchronized burst variant. Timestamp every stage, count progress at 120s separately from drain |

Use the real hooks and API. Provision customers, restaurants and 100 riders near known pickup points. Default capacity two means only 200 simultaneously occupied slots. Continuously free slots by simulating acceptance, pickup and delivery during the run. Do not assume 300 simultaneous assignments. Drive requests independently of responses, sign webhooks, advance legal states, move riders, poll offers and subscribe sampled customers. Use a fast happy-path profile plus a separate stress run injecting delayed accepts, duplicate commands, offline riders and worker restarts. Never mix fault runs into baseline counts.

Capture attempted, successful, rejected, pending and drained orders, assignment throughput, ready-to-offer and ready-to-accept p50/p95/p99, SSE lag, ping latency, SQL waits, errors and queue depth. Check all requested orders were created in-window and account for every ID. Target completion of all assignments within the healthy run and low single-digit-second first offers internally. The brief supplies no percentile SLA or exact completion definition. Report actual in-window counts, failures and drain time separately. Zero assignments cannot pass.

Audit during load and after drain using a read-only test connection and the API event log. Fail on more than one accepted offer per order across history, overlapping reservations per slot, more live holds than slots, assignment without payment, duplicate delivery, unexplained missing work or mismatched actor. Check historical concurrency by sorting issued_at and closed_at per slot with releases before acquisitions at equal time. Cross-check customer-visible state against accepted offer IDs. Preserve redacted violation details and random seed for reproduction. Use API-only checks on public targets and label any unavailable database evidence.

## Browser smoke

Use a disposable evaluation stack with the public mock signing value and disabled LLM. The [Playwright test](../scripts/swagger-smoke.cjs) requires Chrome and Node, creates three actors and exercises delivery and cancellation. It rejects off-origin traffic. Substitute the local port in PowerShell.

```powershell
npm.cmd install --prefix bin/docs-tools --ignore-scripts --no-audit --no-fund playwright@1.66.1
$env:NODE_PATH = (Resolve-Path bin/docs-tools/node_modules).Path
node scripts/swagger-smoke.cjs 8080
```

## P8 verification

[Plan tests](../internal/dispatch/batch_test.go) cover stop order, distance and detour. [Routing fixtures](../internal/dispatch/routing_integration_test.go) exercise immutable destinations, full routes, cancellation and pickup races, revalidation, expiry, ownership, changed ETA, concurrent competition, local exhaustion, threshold, stale pressure and third-claim fairness. The simulator checks historical and active route membership. Run the [policy matrix](SIMULATOR.md#routing-matrix) with identical seeds and pickup timing.

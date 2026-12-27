# P9-C public deployment verification

**27 December 2026 · [Tomato Live on Railway](https://tomato-production-323f144a.up.railway.app/docs) · [source](https://github.com/Sudhanshushekhar6/Tomato)**

**Ready for the small public workflow.** All 98 functional checks passed in one 71.962-second synthetic run. Four orders were delivered and one was deliberately cancelled before payment. All five final owner reads confirmed terminal states. No workload order was left pending. Provider use and public performance at evaluation scale remain unverified.

## Scope and method

* All public requests used the supplied Railway HTTPS origin, with redirects disabled. No production restart, configuration change, private SQL access or load profile was performed. The source comparison used local revision `c86bdd8`. Matching API assets do not identify a running binary's commit.
* Ran the read-only portion of [the assessment script](../scripts/railway-smoke.ps1) through OpenAPI checks. The restricted PowerShell client initially failed before obtaining an HTTP status. The permitted retry completed in 1,403 ms. The full script would mint a different fleet. A temporary in-memory Node 22 client followed its signing and tracking checks and the [simulator](../cmd/simulator/http.go) workflow with explicit control of offers and ping schedules. Credentials stayed in process memory. Only the brief's isolated assessment key was used for signing.
* Functional window 10:33:09.367–10:34:21.319 UTC. One fixture call created three capacity-two riders (A, B, C in increasing pickup distance), one restaurant and two alternating customers. A dedicated synthetic pickup and new actor IDs isolated the cohort logically. The service and stores were shared. No unrelated offer was accepted. Synthetic rows remain in the deployed database. Pings stopped at the end of the test.
* [Request ledger](results/p9c-requests.csv) contains the 130 workload requests in start order, including polling, negative cases and final confirmations. Route IDs are replaced and request IDs truncated. Separate infrastructure probes are excluded. HTTP counts were 68 × 200, 6 × 201, 31 × 204 and 25 intentional 4xx. No workload transport failure or 5xx was observed.
* Milliseconds are client elapsed times from this workstation. HTTP timings include response body consumption except SSE connections, which measure header arrival. SSE frame checks measure elapsed time from connection or triggering request start through frame receipt. The offer search rows measure polling elapsed time and also show the winning GET latency. Offer ages start at first observation, which is later than issuance. Heartbeat age starts at the final successful location request's start. No claim of exact server-side boundary timing follows from those measurements.

## Public infrastructure

| Test | Expected | Actual evidence | HTTP before / after | ms before / after | Result |
|---|---|---|---|---|---|
| [Liveness](https://tomato-production-323f144a.up.railway.app/livez) | 200 ok | ok both times | 200 / 200 | 571 / 455 | PASS |
| [Readiness](https://tomato-production-323f144a.up.railway.app/readyz) | 200 ready | ready both times, covering schema, Redis and worker heartbeat checks | 200 / 200 | 210 / 153 | PASS |
| [API reference](https://tomato-production-323f144a.up.railway.app/docs) | 200 interactive HTML linked to spec | 2,411 characters, matches repository HTML after newline normalization | 200 / 200 | 57 / 57 | PASS |
| [OpenAPI](https://tomato-production-323f144a.up.railway.app/openapi.json) | Exact required routes and schemas | OpenAPI 3.0.3, API version 0.8.0, 14 paths, complete parsed equality with [the local spec](../internal/httpapi/openapi.json) twice | 200 / 200 | 95 / 91 | PASS |
| Reference renderer | Operations and public GET controls | Local markup test of the matching client script and spec produced 14 sections and 4 GET buttons | — | — | PASS |
| Browser interaction | Expand and execute GET in a live browser | Browser control was unreliable. No visual interaction claimed. The page is a custom client, not the Swagger UI distribution. The brief requires OpenAPI at /docs | — | — | NOT VERIFIED |
| Railway dashboard | All three services online | Tomato, Postgres with volume and Redis reported Online | — | — | PASS |

Probes ran at 10:29:22–23 and 10:44:46–47 UTC. The first request of each group used a new client. The read-only PowerShell check was an additional pass.

## Observed request timing

| Scope | n | p50 ms | p95 ms | p99 ms | Max ms |
|---|---:|---:|---:|---:|---:|
| All functional requests | 130 | 79 | 251 | 394 | 1122 |
| Successful requests | 105 | 83 | 254 | 394 | 1122 |
| Successful location posts | 31 | 175 | 344 | 394 | 394 |
| Offer reads | 26 | 75 | 217 | 219 | 219 |
| Expected rejections | 25 | 70 | 172 | 196 | 196 |

Nearest-rank percentiles describe this small sample. They do not establish throughput or service-level guarantees. Actor provisioning was the slowest request. API latency excludes the 30s and 60s deliberate waits. Assignment time here was controlled by the client, so it is unsuitable for capacity planning.

## Functional evidence

### Actors, authentication and payment

| # | Test | Expected | Observed evidence | HTTP | ms | Result | Request |
|---:|---|---|---|---:|---:|---|---|
| 1 | Provision synthetic actors | 200 3 riders x2, 1 kitchen, 2 customers | 3 riders, capacity 2 each, 1 restaurant, 2 customers. Six distinct actor slots with IDs and JWT-shaped tokens | 200 | 1122 | PASS | #1 |
| 2 | Customer lists rider offers | 403 forbidden | forbidden | 403 | 196 | PASS | #2 |
| 3 | B updates A’s location | 404 not_found | not_found | 404 | 65 | PASS | #3 |
| 4 | Latitude out of range | 400 invalid_request | invalid_request | 400 | 67 | PASS | #4 |
| 5 | A before dispatch | 200 offers [] | Empty array | 200 | 73 | PASS | #5 |
| 6 | Initial GPS A | 204 empty response | 204 | 204 | 62 | PASS | #6 |
| 7 | Initial GPS B | 204 empty response | 204 | 204 | 62 | PASS | #7 |
| 8 | Initial GPS C | 204 empty response | 204 | 204 | 62 | PASS | #8 |
| 9 | O1 create | 201 PLACED, UUID, total 100 | PLACED, UUID, total 100 | 201 | 102 | PASS | #9 |
| 10 | O1 identical create retry | 201 same PLACED UUID and total | Same ID, status and total | 201 | 77 | PASS | #10 |
| 11 | O1 reused key with changed total | 409 key_reused | key_reused | 409 | 65 | PASS | #11 |
| 12 | No JWT | 401 unauthorized | unauthorized | 401 | 88 | PASS | #12 |
| 13 | Owner reads O1 | 200 PLACED | PLACED, same ID and total | 200 | 61 | PASS | #13 |
| 14 | Non-owner reads O1 | 404 not_found | not_found | 404 | 55 | PASS | #14 |
| 15 | Non-owner tracks O1 | 404 not_found | not_found | 404 | 74 | PASS | #15 |
| 16 | Non-owner asks about O1 | 404 not_found | not_found | 404 | 70 | PASS | #16 |
| 17 | O1 customer ACCEPTED | 403 reject | forbidden | 403 | 79 | PASS | #17 |
| 18 | O1 unpaid kitchen acceptance | 409 reject | payment_required | 409 | 83 | PASS | #18 |
| 19 | O1 PLACED directly to READY | 409 reject | illegal_transition | 409 | 70 | PASS | #19 |
| 20 | Signed payload with whitespace appended | 401 invalid_signature | invalid_signature | 401 | 50 | PASS | #20 |
| 21 | O1 payment | 200 received true | received true | 200 | 79 | PASS | #21 |
| 22 | Repeat accepted payment | 409 payment_replay | payment_replay | 409 | 59 | PASS | #22 |
| 23 | O1 ACCEPTED | 200 same ID and total | ACCEPTED | 200 | 118 | PASS | #23 |

### Dispatch, capacity and parallel acceptance

| # | Test | Expected | Observed evidence | HTTP | ms | Result | Request |
|---:|---|---|---|---:|---:|---|---|
| 24 | Open O1 tracking | 200 text/event-stream | text/event-stream | 200 | 65 | PASS | #24 |
| 25 | O1 SSE initial | Initial snapshot | ACCEPTED v3, unassigned, null ETA | 200 | 84 | PASS | #24 |
| 26 | O1 READY | 200 same ID and total | READY | 200 | 102 | PASS | #25 |
| 27 | O1 nearest rider | single matching offer on A | A after 1 poll(s), GET 167 ms | 200 | 194 | PASS | #26 |
| 28 | B accepts A’s O1 offer | 404 rejected | not_found | 404 | 59 | PASS | #29 |
| 29 | O2 create | 201 PLACED, UUID, total 100 | PLACED | 201 | 87 | PASS | #30 |
| 30 | O2 payment | 200 received true | 200 | 200 | 81 | PASS | #31 |
| 31 | O2 ACCEPTED | 200 same ID and total | received true | 200 | 68 | PASS | #32 |
| 32 | O2 READY | 200 same ID and total | READY | 200 | 83 | PASS | #33 |
| 33 | O2 nearest rider has one slot | single matching offer on A | A after 2 poll(s), GET 53 ms | 200 | 630 | PASS | #37 |
| 34 | O3 create | 201 PLACED, UUID, total 100 | PLACED | 201 | 95 | PASS | #40 |
| 35 | O3 payment | 200 received true | 200 | 200 | 76 | PASS | #41 |
| 36 | O3 ACCEPTED | 200 same ID and total | ACCEPTED | 200 | 72 | PASS | #42 |
| 37 | O3 READY | 200 same ID and total | READY | 200 | 95 | PASS | #43 |
| 38 | O3 while A has two pending holds | single matching offer on B | B after 2 poll(s), GET 70 ms | 200 | 610 | PASS | #48 |
| 39 | A accepts O2 concurrently | 200 READY, same order | READY | 200 | 94 | PASS | #52 |
| 40 | A accepts O1 concurrently | 200 READY, same order | READY | 200 | 120 | PASS | #50 |
| 41 | A repeats O1 concurrently | 200 READY, same order | received true | 200 | 138 | PASS | #51 |
| 42 | B tries O1 concurrently | 404 rejected | not_found | 404 | 172 | PASS | #53 |
| 43 | A reservations converted | 200 zero open offers | No remaining offers for A | 200 | 53 | PASS | #54 |
| 44 | O1 delivery before pickup | 409 reject | illegal_transition | 409 | 57 | PASS | #55 |

### Movement, expiry and heartbeat

| # | Test | Expected | Observed evidence | HTTP | ms | Result | Request |
|---:|---|---|---|---:|---:|---|---|
| 45 | O1 SSE ready | READY | READY v4 | 200 | 473 | PASS | #24 |
| 46 | O1 SSE assignment | Assigned and fresh | ASSIGNED v5, READY, fresh rider, estimated ETA | 200 | 214 | PASS | #24 |
| 47 | A moved then silent | 204 GPS refresh | 204 | 204 | 59 | PASS | #56 |
| 48 | O1 SSE new position | New rider position | Fresh changed position, estimated ETA | 200 | 927 | PASS | #24 |
| 49 | ETA after moving farther from pickup | 7 then 9 min at 20 km/h | 7 -> 9 min | 200 | 927 | PASS | #56 |
| 50 | Where is my order? | 200 READY assigned future ETA | Same order, READY, assigned, future ETA | 200 | 65 | PASS | #57 |
| 51 | B still sees O3 | 200 original offer present | Present at +26,233 ms | 200 | 219 | PASS | #68 |
| 52 | B accepts O3 at +31,006 ms | 409 rejected | offer_unavailable | 409 | 169 | PASS | #71 |
| 53 | B expiry | 200 original offer absent | Absent after deadline | 200 | 169 | PASS | #72 |
| 54 | O3 after B expires | single matching offer on C | C after 1 poll(s), GET 147 ms | 200 | 218 | PASS | #75 |
| 55 | O3 accept | 200 READY, same order | READY | 200 | 100 | PASS | #78 |
| 56 | O3 PICKED_UP | 200 same ID and total | PICKED_UP | 200 | 79 | PASS | #79 |
| 57 | O3 DELIVERED | 200 same ID and total | DELIVERED | 200 | 81 | PASS | #80 |
| 58 | O2 PICKED_UP | 200 same ID and total | PICKED_UP | 200 | 68 | PASS | #81 |
| 59 | O2 DELIVERED | 200 same ID and total | DELIVERED | 200 | 80 | PASS | #82 |
| 60 | O1 SSE comment | Heartbeat around 15 s | Heartbeat comment | 200 | 15066 | PASS | #24 |
| 61 | Second O1 subscriber | 200 text/event-stream | text/event-stream | 200 | 283 | PASS | #93 |
| 62 | O1 SSE still fresh at 56s | Online before 60 s | Fresh rider and ETA at 56.5 s | 200 | 334 | PASS | #93 |
| 63 | O1 silent rider | Offline at or after 60 s | RIDER_OFFLINE, null rider and ETA | 200 | 60931 | PASS | #24 |
| 64 | Why is it late? | 200 READY offline no ETA | Same order, READY, missing heartbeat, RIDER_OFFLINE, null ETA | 200 | 189 | PASS | #94 |

### Offline exclusion, recovery and replay

| # | Test | Expected | Observed evidence | HTTP | ms | Result | Request |
|---:|---|---|---|---:|---:|---|---|
| 65 | O4 create | 201 PLACED, UUID, total 100 | PLACED | 201 | 251 | PASS | #95 |
| 66 | O4 payment | 200 received true | received true | 200 | 81 | PASS | #98 |
| 67 | O4 ACCEPTED | 200 same ID and total | ACCEPTED | 200 | 102 | PASS | #99 |
| 68 | O4 READY | 200 same ID and total | READY | 200 | 78 | PASS | #100 |
| 69 | O4 while A has a free slot but is offline | single matching offer on B | B after 1 poll(s), GET 83 ms | 200 | 162 | PASS | #102 |
| 70 | O4 accept | 200 READY, same order | READY | 200 | 101 | PASS | #104 |
| 71 | O4 PICKED_UP | 200 same ID and total | PICKED_UP | 200 | 92 | PASS | #105 |
| 72 | O4 DELIVERED | 200 same ID and total | DELIVERED | 200 | 81 | PASS | #106 |
| 73 | A online again | 204 refresh | 204 | 204 | 66 | PASS | #107 |
| 74 | O1 SSE ETA restored | ETA on new ping | Fresh position and ETA restored | 200 | 850 | PASS | #24 |
| 75 | O1 PICKED_UP | 200 same ID and total | PICKED_UP | 200 | 103 | PASS | #108 |
| 76 | O1 SSE pickup | Pickup with ETA | PICKED_UP v6 with ETA | 200 | 1013 | PASS | #24 |
| 77 | O1 DELIVERED | 200 same ID and total | DELIVERED | 200 | 140 | PASS | #109 |
| 78 | O1 SSE delivery | Delivery event | DELIVERED v7, delivery ETA reason | 200 | 941 | PASS | #24 |
| 79 | Reopen delivered O1 | 409 reject | illegal_transition | 409 | 73 | PASS | #110 |
| 80 | O1 reconnect with Last-Event-ID 1 | 200 text/event-stream | text/event-stream | 200 | 72 | PASS | #111 |
| 81 | O1 SSE terminal snapshot | Latest terminal state | DELIVERED v7 | 200 | 74 | PASS | #111 |
| 82 | Replay after version 1 | v2-7 one PAID and one ASSIGNED | 2 PAID,3 ACCEPTED,4 READY,5 ASSIGNED,6 PICKED_UP,7 DELIVERED | 200 | 124 | PASS | #111 |

### Cancellation, limits and final reads

| # | Test | Expected | Observed evidence | HTTP | ms | Result | Request |
|---:|---|---|---|---:|---:|---|---|
| 83 | O5 create | 201 PLACED, UUID, total 100 | PLACED | 201 | 77 | PASS | #112 |
| 84 | O5 CANCELLED | 200 same ID and total | CANCELLED | 200 | 106 | PASS | #113 |
| 85 | Accept cancelled O5 | 409 reject | illegal_transition | 409 | 80 | PASS | #114 |
| 86 | Malformed support 1 | 400 invalid_request | invalid_request | 400 | 73 | PASS | #115 |
| 87 | Malformed support 2 | 400 invalid_request | invalid_request | 400 | 53 | PASS | #116 |
| 88 | Malformed support 3 | 400 invalid_request | invalid_request | 400 | 54 | PASS | #117 |
| 89 | Malformed support 4 | 400 invalid_request | invalid_request | 400 | 53 | PASS | #118 |
| 90 | Support rate limit | 429 Retry-After >= 1 | rate_limited Retry-After 2s | 429 | 53 | PASS | #119 |
| 91 | Second customer after 429 | 400 independent validation | invalid_request | 400 | 74 | PASS | #120 |
| 92 | O1 final | 200 DELIVERED | DELIVERED | 200 | 60 | PASS | #122 |
| 93 | O2 final | 200 DELIVERED | DELIVERED | 200 | 55 | PASS | #124 |
| 94 | O3 final | 200 DELIVERED | DELIVERED | 200 | 59 | PASS | #126 |
| 95 | O4 final | 200 DELIVERED | DELIVERED | 200 | 57 | PASS | #128 |
| 96 | O5 final | 200 CANCELLED | CANCELLED | 200 | 53 | PASS | #130 |
| 97 | Successful location requests | 204 on every valid ping | 31/31 HTTP 204, maximum 394 ms | 204 | 394 | PASS | CSV |
| 98 | Error envelopes | Structured JSON errors with request IDs | All 25 errors had code, message and request ID with matching header prefix | 4xx | 50–196 | PASS | CSV |

The valid location sample includes initial positions, an intentional movement and recovery, and continued five-second pings for B and C. The pre-pickup ETA check used the [implemented model](../internal/tracking/reader.go) with 20 km/h, 1.3 times straight-line distance, upward minute rounding and a two-minute pickup allowance. A deliberately moved farther from the restaurant. The displayed remaining time rose as expected. No exact position or credential was retained in this report.

O1 and O2 held both of A's slots before either acceptance. O3 went to B, then to C after expiry while A was still full. O2 was delivered to release a slot before the offline test. O4 then went to B despite A being closer. O1 replay contained exactly one PAID and one ASSIGNED event, including after parallel acceptance. These are black-box observations. Only O1 had its full post-placement history replayed. Public responses alone cannot prove all database invariants.

## Redis recovery and local evidence

The user reported a persistent PostgreSQL volume and no Redis volume. [The relay](../internal/dispatch/relay.go) leases committed SQL work for five seconds. Publishing does not mark work consumed. Successful publication schedules another notification in 30 seconds while the work remains unconsumed. Failed publication backs off. [The worker](../internal/dispatch/service.go) recreates missing consumer groups, reclaims messages idle for 30 seconds when the stream survives, and acknowledges only after durable processing. [The matcher](../internal/dispatch/match.go) validates the current SQL generation and eligibility. [Reconciliation](../internal/dispatch/reconcile.go) runs every ten seconds to repair missing work under an order lock. Quarantined work requires operator action.

A lost Redis instance can erase the stream, consumer group, rider freshness and limiter buckets. A deleted stream has no pending entries to reclaim. SQL republication can restore dispatch, with extra delay. Riders need fresh pings for availability and ETA. Budgets may reset. During a limiter outage support and evaluation fail closed, while other budgets fall back locally. SQL retains orders, payments, offers, capacity and deadlines. No live failure was injected.

The following existing tests ran on disposable **local** PostgreSQL and Redis with the race detector, independently of the public workflow. Durations are Go test times in seconds, not Railway measurements. HTTP status is inapplicable. The stream-loss fixture forces work due to test recovery without waiting a full republish interval.

```powershell
go test -race -p=1 -tags=integration -count=1 -v -run 'Test(REC[123]|LOC2OfflineAndRecovery|SSE2Recovery|RATE1|DSP2Capacity|DSP3Deadline|LOC2Boundary|AI1Protocol|AI2Failure)' ./internal/dispatch ./internal/httpapi ./internal/riders ./internal/support
```

| Test | Expected | Observed | HTTP | Seconds | Result |
|---|---|---|---|---:|---|
| TestDSP2Capacity | Concurrent demand stays within slot capacity | Assertions passed | — | 8.50 | PASS |
| TestDSP3Deadline | Acceptance respects database deadline | Assertions passed | — | 2.99 | PASS |
| TestREC1LeaseAndDuplicatePublish | Abandoned lease and duplicate publication recover safely | Assertions passed | — | 1.08 | PASS |
| TestREC2AbandonedMessages | Pending messages reclaimed without duplicate effects | Assertions passed | — | 1.38 | PASS |
| TestREC2TrimmingAndStreamLoss | Group recreated and lost notification republished once due | Assertions passed | — | 0.62 | PASS |
| TestREC3Outages | Failed publication and processing recover without premature acknowledgement | Assertions passed | — | 0.39 | PASS |
| TestREC3LockWaitAndRollback | Lock conflict and rollback preserve work | Assertions passed | — | 1.40 | PASS |
| TestREC3ExpiryRollback | Failed expiry leaves recoverable work | Assertions passed | — | 0.50 | PASS |
| TestREC3PoisonAndReconcile | Poison work quarantined and eligible stranded work repaired | Assertions passed | — | 0.59 | PASS |
| TestRATE1 | Replica budgets and degraded behavior follow policy | Assertions passed | — | 1.82 | PASS |
| TestLOC2OfflineAndRecovery | Stale rider excluded, ping restores eligibility | Assertions passed | — | 0.92 | PASS |
| TestAI2Failure | Mock provider failures use grounded fallback | Assertions passed | — | 0.85 | PASS |
| TestSSE2Recovery | Tracking survives dependency recovery | Assertions passed | — | 4.49 | PASS |
| TestLOC2Boundary | Freshness switches at the 60-second boundary | Assertions passed | — | 0.00 | PASS |
| TestAI1Protocol | Mock provider accepts tool contract | Assertions passed | — | 0.21 | PASS |

The [recovery fixtures](../internal/dispatch/recovery_integration_test.go) simulate stream deletion, failed publication, pending work and SQL loss inside isolated namespaces. Docker warned about its Jobs extension at teardown. A follow-up inventory found no remaining containers, volumes or networks for this test project.

## Remaining gates in priority order

| Priority and test | Expected | Actual evidence and next decision | HTTP | ms | Result |
|---|---|---|---|---|---|
| 1. External LLM | Two accepted plans, three scoped tool executions and no new fallback or provider failures | Both answers matched the controlled order, including the loss of heartbeat. The observability query did not yield the required counters. Check `support totals` around 10:33:09–10:34:21 UTC for the two questions on the same replica. [The renderer](../internal/support/service.go) can produce the same output locally. Neither provider success nor fallback was established for this run | 200 / 200 | 65 / 189 | NOT VERIFIED |
| 2. Evaluation throughput | 100 riders, 300 orders in 120s, also the separate 200-order profile | Neither workload was authorized. The supplied Free limits of 1 vCPU and 512 MB per service are assumptions. Check credit headroom, throttling, memory, SQL waits and queue lag before any approved run | — | — | NOT VERIFIED |
| 3. Hosted storage recovery | Restore new work and rider freshness after Redis loss | Local evidence above only. Keep fresh five-second pings, monitor queue age and avoid a restart during evaluation. Review persistence options separately | — | — | NOT VERIFIED |
| 4. Database-wide invariants | No duplicate assignments, capacity violations or stranded eligible work | No private SQL audit on the hosted database. Public offer behavior, replay and final states passed. Use a scoped read-only audit on a future authorized isolated run | — | — | NOT VERIFIED |

Keep the anonymous evaluator hook and public assessment signing value isolated from real customers and payments. The rate-limit check demonstrates a live bonus. Cross-replica behavior was covered by the local test only. No hosting configuration, application logic or deployment was changed.

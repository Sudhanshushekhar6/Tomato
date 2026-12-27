# Local performance evidence

See the [reproduction guide](SIMULATOR.md) and [verification notes](VERIFICATION.md). These are local measurements on a shared Windows workstation. They do not predict public ingress latency.

## Environment and method

* Intel64 Family 6 Model 154 Stepping 4, 12 logical CPUs. Docker Desktop engine 29.10.2 reported 12 CPUs and 3,933,425,664 bytes of memory. Native Go 1.27.5 client, one Linux app container with embedded worker and tracking hub, local PostgreSQL 17.6 and Redis 7.4.5. No external provider or proxy.
* Seed 42, ten customers, one kitchen, two slots per rider, 400 ms polling, a ping every five seconds and rotating SSE samples. The standard fleet has 100 riders. Pickup and delivery use compressed delays. Separate Compose projects and fresh databases per row. Builds finished before measurement except for the explicit contention runs. The runner used prebuilt local images and loopback ports.
* C/A/D counts creations, assignments and deliveries through the window cutoff. Final includes drain. A has 10 seconds of arrivals, B has 120. The final B checkout starts 400 ms before cutoff, so a normal poll cycle can put acceptance across that boundary. Burst has a 15 second observation window. Failures counts unexpected HTTP failures. Issues also include stream and SQL errors. HTTP 0 means no response. Missing final SQL measurements invalidate a run even if the violation dictionary is empty.
* Click a run for its p50/p95/p99 by operation, audit counts, queue measurements, sampled pool occupancy, cumulative Redis presence time, cgroup CPU and memory, goroutines and slow-client drops. Max work counts unconsumed records including scheduled retries. The server samples can miss peaks. Time percentiles are per request or event, without weighting by rider. The healthy profiles require zero audit errors, violations, HTTP failures and missing completions at drain.

## P7

The small initial smoke exposed an ambiguous SQL column. The audit now qualifies event fields. The first two B attempts coincided with host sleep and resume, interrupting connections. The contention trial completed all orders but had an audit error with no SQLSTATE recorded. We retained all three failed measurements and the failed smoke. Later measurements used a temporary Windows execution-state request to avoid sleep during a run. New audits use indexed history lookups and record SQLSTATE when supplied.

An after-drain EXPLAIN ANALYZE in A1 found index-only scans on outbox_due (0.164 ms) and offers_due (0.108 ms), and a bitmap index scan on orders_ready (0.350 ms). These empty-queue probes verify access paths only. The first burst showed pool contention and queue growth. The relay already pipelined XADD. It now sends up to 32 token-guarded acknowledgements in one pgx batch in UUID order. Lost replies still permit retry by lease expiry. There is no change to locking on business rows, the worker pool, durability or polling frequency.

| Raw run | Window C/A/D | Final A/D | Seconds | Failures | SQL samples | Issues | p95 offer / assign / API / GPS / SSE ms | Max work | Pool waits | Routes |
|---|---|---|---:|---:|---:|---|---|---:|---:|---:|
| [p7-a1-plan](results/p7-a1-plan.json) | 200/194/176 | 200/200 | 11.603 | 0 | 5 | none | 349.78 / 696.25 / 29.33 / 15.74 / 978.06 | 5 | 76 | – |
| [p7-a2](results/p7-a2.json) | 200/193/183 | 200/200 | 11.804 | 0 | 5 | none | 420.92 / 743.87 / 57.97 / 46 / 1101.34 | 8 | 347 | – |
| [p7-a3](results/p7-a3.json) | 200/189/178 | 200/200 | 11.824 | 0 | 5 | none | 637 / 1045.24 / 135.22 / 90.6 / 956.51 | 6 | 1198 | – |
| [p7-b1](results/p7-b1.json) | 59/58/56 | 58/56 | 773.186 | 230 | 7 | DELIVERED HTTP 0 × 2, audit query × 2, create HTTP 0 × 3, location HTTP 0 × 125, poll HTTP 0 × 100 | – / – / 180.96 / 3830.78 / – | 1 | 295 | – |
| [p7-b2](results/p7-b2.json) | 300/299/298 | 300/299 | 183.943 | 210 | 38 | DELIVERED HTTP 0 × 1, SSE closed early × 1, audit query × 2, location HTTP 0 × 109, poll HTTP 0 × 100 | – / – / 12.46 / 24.3 / – | 1 | 119 | – |
| [p7-b3](results/p7-b3.json) | 300/299/298 | 300/300 | 120.904 | 0 | 40 | none | 259.67 / 583.76 / 18.09 / 16.03 / 889.66 | 1 | 216 | – |
| [p7-b4](results/p7-b4.json) | 300/299/298 | 300/300 | 121.332 | 0 | 41 | none | 261.99 / 592.02 / 13.34 / 10.59 / 915.32 | 1 | 139 | – |
| [p7-burst-opt](results/p7-burst-opt.json) | 300/300/300 | 300/300 | 15.004 | 0 | 6 | none | 3749.9 / 3971.85 / 69.72 / 30.73 / 956.58 | 144 | 4114 | – |
| [p7-burst](results/p7-burst.json) | 300/300/300 | 300/300 | 15.002 | 0 | 6 | none | 2680.1 / 2881.25 / 47.81 / 24.14 / 942.34 | 163 | 3346 | – |
| [p7-burst2](results/p7-burst2.json) | 300/300/300 | 300/300 | 15.001 | 0 | 6 | none | 1373.67 / 1582.4 / 18.99 / 7.87 / 908.17 | 99 | 1693 | – |
| [p7-contend](results/p7-contend.json) | 300/300/298 | 300/300 | 121.153 | 0 | 35 | audit query × 1 | 342.47 / 690.36 / 46.28 / 52.6 / 919.22 | 1 | 620 | – |
| [p7-contend2](results/p7-contend2.json) | 300/299/298 | 300/300 | 121.604 | 0 | 40 | none | 306.15 / 672.76 / 47.6 / 45.78 / 959.34 | 1 | 197 | – |
| [p7-fault](results/p7-fault.json) | 20/11/11 | 12/12 | 1036.891 | 35 | 19 | SSE closed early × 1, audit query × 1, audit query context × 1, location HTTP 0 × 18, poll HTTP 0 × 17 | – / – / 16.61 / 363.43 / – | 1 | 10 | – |
| [p7-fault2](results/p7-fault2.json) | 20/11/10 | 20/20 | 100.9 | 0 | 34 | none | 263.78 / 91735.04 / 8.22 / 8.08 / 954.12 | 1 | 4 | – |
| [p7-smoke](results/p7-smoke.json) | 12/11/11 | 12/12 | 7.3 | 0 | 0 | audit query × 3 | – / – / 13.86 / 12.76 / – | 0 | 4 | – |

### P7 findings

A1 and A2 plus B3 and B4 completed with no HTTP errors, violations or throttling. B3 and B4 had 299 assignments and 298 deliveries at the cutoff and drained completely in 120.904 and 121.332 seconds. B3 assignment p50/p95/p99 was 361.88/583.76/648.73 ms. Its app used 69.31 CPU seconds and peaked at 26,939,392 bytes. Its 3614 measured Redis presence calls averaged 689 microseconds. Sampled queue lag, worker errors and slow drops were zero. The contention repeat overlapped a successful forced Go rebuild and raised p95 to 672.76 ms. It did not reproduce the earlier 282 assignments. Host sleep interrupted fault run one. The clean fault repeat had four silent riders, four deliberately ignored offers and 18 expirations, draining in 100.9 seconds.

The original burst's 2881 ms p95 assignment rose to 3972 ms after batching acknowledgements, then fell to 1582 ms in the fresh repeat. Maximum sampled outbox depth moved from 163 to 144 and 99. The page change reduces round trips by construction. Host variability and sample count preclude attributing a speedup to it. We kept the 16-connection pool, three consumers, 250 ms relay cadence, Redis presence pipeline, shared tracking batches and retry strategy. These runs do not justify weakening transactional checks or tuning public proxy limits.

## First P8 matrix

All arms use a two-second pickup with 400 ms polling. See [reproduction flags](SIMULATOR.md#routing-matrix). Off is the ordinary matcher, batch enables only route planning, surge enables only the demand signal and both enables both policies. A and B use the same arrival windows as P7. Only compare across flags within a matrix. The scripts counted every unexpected acceptance conflict as a failure even if subsequent dispatch succeeded.

| Raw run | Window C/A/D | Final A/D | Seconds | Failures | SQL samples | Issues | p95 offer / assign / API / GPS / SSE ms | Max work | Pool waits | Routes |
|---|---|---|---:|---:|---:|---|---|---:|---:|---:|
| [p8-batch-b](results/p8-batch-b.json) | 300/300/294 | 300/300 | 122.586 | 5 | 40 | accept HTTP 409 × 5 | 405.42 / 856.93 / 78.48 / 70.45 / 960.13 | 3 | 1353 | 146 |
| [p8-batch-burst](results/p8-batch-burst.json) | 300/300/300 | 300/300 | 15.003 | 9 | 6 | accept HTTP 409 × 9 | 4670.87 / 5039.21 / 85.25 / 40.76 / 982.89 | 200 | 3964 | 147 |
| [p8-both-a](results/p8-both-a.json) | 178/102/78 | 200/200 | 15.405 | 2 | 5 | accept HTTP 409 × 2 | 4556.75 / 4870.3 / 561.17 / 594.81 / 992.29 | 63 | 4511 | 93 |
| [p8-both-b](results/p8-both-b.json) | 300/299/293 | 300/300 | 123.207 | 5 | 40 | accept HTTP 409 × 5 | 455.74 / 889.26 / 88.37 / 85.04 / 920.69 | 7 | 2188 | 157 |
| [p8-both-burst](results/p8-both-burst.json) | 300/300/252 | 300/300 | 17.709 | 7 | 6 | accept HTTP 409 × 7 | 7782.11 / 8194.69 / 432.67 / 863.4 / 1166.07 | 228 | 6464 | 155 |
| [p8-off-a](results/p8-off-a.json) | 200/192/144 | 200/200 | 13.854 | 0 | 5 | none | 586.79 / 1035.11 / 87.57 / 98.03 / 977.3 | 7 | 700 | 0 |
| [p8-off-b](results/p8-off-b.json) | 300/300/293 | 300/299 | 180.009 | 2 | 56 | DELIVERED HTTP 503 × 1, SSE closed early × 1, poll HTTP 0 × 1, undrained × 1 | 1421.18 / 2891.87 / 260.96 / 309.6 / 1016.91 | 5 | 8624 | 0 |
| [p8-off-burst](results/p8-off-burst.json) | 300/295/212 | 300/300 | 20.095 | 0 | 7 | none | 6288.69 / 6562.73 / 433.23 / 596.44 / 1121.35 | 185 | 7624 | 0 |
| [p8-surge-b](results/p8-surge-b.json) | 300/299/294 | 300/300 | 122.611 | 0 | 39 | none | 810.06 / 1239.67 / 224.29 / 277.48 / 989.29 | 2 | 5088 | 0 |
| [p8-surge-burst](results/p8-surge-burst.json) | 300/174/132 | 300/300 | 21.06 | 0 | 7 | none | 11308.82 / 11595.62 / 673.05 / 763.27 / 1075.11 | 206 | 7871 | 0 |

Six of ten trials failed. With options off, B recorded a delivery 503, failed poll and early stream close. One assigned order remained undelivered at the 180-second drain limit, so the audit failed. Its sampled pool wait reached 628,885 ms summed over callers. A subsequent Windows counter sample found 151 MB available and 93.6% CPU use. Another sample found 70 MB available. This is consistent with resource pressure but does not establish the source of the 503. No unrelated applications were stopped.

The other five unsuccessful runs encountered 28 HTTP 409 responses to attempted offer acceptance. Every order in those runs did reach delivery. The only-batching B and the combined B had 146 and 157 routes. More than 150 plans for 300 orders was possible when a surviving unpicked order rejoined a new route after closure. This did not produce a second assignment but could accumulate detours. The revised implementation enforces one lifetime plan per order. It filters obsolete proposals from polls, schedules replacement on the expiry sweep as well as on stale acceptance, and groups candidate occupancy checks. A genuine race after poll can still produce a correct 409. The two stores and each report remain separate across all attempts.

## Revised P8 matrix

The same seed, customer and rider counts, five-second pings, tracking and arrival schedules use 2500 ms pickup and one-second polling in each arm. These trials use the lifetime route bound, stale proposal filtering and sweep, and grouped eligibility query. The restart test has a different profile, detailed below. Twelve of these 13 trials had no errors. In the entire archive 26 of 38 trials had no reported failures or missing completions. We retain all 12 unsuccessful attempts.

| Raw run | Window C/A/D | Final A/D | Seconds | Failures | SQL samples | Issues | p95 offer / assign / API / GPS / SSE ms | Max work | Pool waits | Routes |
|---|---|---|---:|---:|---:|---|---|---:|---:|---:|
| [p8r-batch-b](results/p8r-batch-b.json) | 300/300/290 | 300/300 | 123.152 | 0 | 40 | none | 257.13 / 1145.95 / 16.52 / 12.99 / 910.32 | 2 | 10 | 126 |
| [p8r-batch-burst](results/p8r-batch-burst.json) | 300/300/240 | 300/300 | 16.451 | 0 | 6 | none | 6938.72 / 7841.13 / 118.9 / 72.69 / 949.73 | 238 | 2791 | 135 |
| [p8r-both-a](results/p8r-both-a.json) | 199/128/91 | 200/200 | 17.003 | 1 | 6 | accept HTTP 409 × 1 | 2172.38 / 3101.9 / 333.34 / 222.21 / 994.37 | 57 | 1931 | 93 |
| [p8r-both-a2](results/p8r-both-a2.json) | 200/182/122 | 200/200 | 15.002 | 0 | 6 | none | 327.08 / 1196.74 / 34.42 / 13.93 / 963.96 | 8 | 15 | 93 |
| [p8r-both-b](results/p8r-both-b.json) | 300/300/291 | 300/300 | 123.409 | 0 | 41 | none | 276.1 / 1187.28 / 19.33 / 12.66 / 974.11 | 1 | 73 | 119 |
| [p8r-both-burst](results/p8r-both-burst.json) | 300/300/300 | 300/300 | 15.005 | 0 | 6 | none | 6061 / 7987.09 / 52.32 / 34.66 / 993.57 | 246 | 1247 | 137 |
| [p8r-off-a](results/p8r-off-a.json) | 200/183/116 | 200/200 | 15.153 | 0 | 6 | none | 402.93 / 1289.54 / 69.34 / 37.03 / 918.76 | 5 | 164 | 0 |
| [p8r-off-a2](results/p8r-off-a2.json) | 200/182/125 | 200/200 | 14.105 | 0 | 5 | none | 431.4 / 1245.25 / 41.5 / 17.99 / 973.06 | 6 | 20 | 0 |
| [p8r-off-b](results/p8r-off-b.json) | 300/299/291 | 300/300 | 123.421 | 0 | 41 | none | 293.43 / 1179.04 / 30.71 / 25.22 / 906.9 | 2 | 71 | 0 |
| [p8r-off-burst](results/p8r-off-burst.json) | 300/300/299 | 300/300 | 15.656 | 0 | 6 | none | 6684.67 / 7581.43 / 149.87 / 99.94 / 977.85 | 198 | 2490 | 0 |
| [p8r-restart](results/p8r-restart.json) | 20/12/11 | 20/20 | 99.2 | 0 | 33 | none | 258.29 / 91162.54 / 25.87 / 25.96 / 845.87 | 1 | 8 | 0 |
| [p8r-surge-b](results/p8r-surge-b.json) | 300/297/291 | 300/300 | 124.007 | 0 | 41 | none | 260.73 / 1171.88 / 62.53 / 50.22 / 963.93 | 1 | 43 | 0 |
| [p8r-surge-burst](results/p8r-surge-burst.json) | 300/300/300 | 300/300 | 15.003 | 0 | 6 | none | 5113.21 / 5834.4 / 25.89 / 8.04 / 962.59 | 180 | 969 | 0 |

### Interpretation

Both revised A repeats reached 182 assignments at ten seconds and completed all 200 orders. The combined repeat formed 93 routes and delivered 122 by cutoff versus 125 with flags off. P95 assignment fell from 1245 to 1197 ms. The first combined trial had one 409 and only 199 creations by ten seconds. The unchanged repeat provides additional evidence.

All four revised B trials created 300 orders each within two minutes. They delivered 290–291 orders at cutoff and all 1200 after drain with 163 successful audits, no HTTP failures and no invariant violations. The baseline had 299 in-window assignments. The combined trial had 300 with 119 shared routes, or 238 orders paired. Batching alone formed 126 routes. Combined p95 assignment was 1187 ms versus 1179 ms for ordinary dispatch. P95 API latency was 19.33 versus 30.71 ms. App CPU was 41.05 versus 55.67 seconds, peak bytes 25,681,920 versus 26,247,168 and measured mean presence time 563 versus 973 microseconds. Sampled stream lag and slow drops were zero in the four paced B runs. The surge-only run assigned 297 at cutoff. The healthy workload does not establish a sustained hot zone. The controlled SUR1 fixture demonstrates priority, fallback distance and fairness.

All four revised bursts assigned 300 by 15 seconds and drained 300 deliveries. Combined p95 assignment was 7987 ms versus 7581 ms baseline. Batching alone delivered 240 by that deadline. The strongest measured benefit is the number of shared plans. These accelerated independent delivery timers cannot establish fuel savings or real road travel time. Keep optional policies off for ordinary evaluation unless the environment and real client behavior have been checked.

### Restart under load

A separate two-replica test used the driver with -orders 20 -duration 10s -riders 20 -accept 0.8 -offline 0.1 -duplicate -drain 150s and both policies off. The target was replica one. Four seconds into the run the harness issued docker restart -t 0 on the disposable project's second app container. The report recorded 17 expirations, three deliberately ignored offers, four silent riders and 33 clean audits. All 20 orders finished in 99.2 s. The restart trial's app log maxima span replicas while cgroup readings represent the first app only. The driver report survived a subsequent tool disconnect. The enclosing shell exit code for that trial was unavailable.

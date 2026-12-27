# P9-D | Live Gemini tool-calling verification

**PASS for the configured external provider.** On 27 December 2026 the [public Railway backend](https://tomato-production-323f144a.up.railway.app/docs) accepted four external tool plans, executed five scoped reads and recorded zero failures and zero fallbacks. The operator identified the configuration as `chat-completions`, `gemini-3.5-flash-lite` and `2500ms`. The application counters verify external planning. They do not independently identify the vendor, model revision or provider-only response time.

## Public synthetic run

The client ran from 11:04:14 to 11:04:59 UTC (16:34:14–16:34:59 IST). One fixture call created two customers, one restaurant and one rider. A temporary client used the public APIs, including signed mock payment, restaurant transitions, dispatch, rider acceptance, movement, pickup, delivery and a final owner read. The run took 44.834 seconds across 36 requests including 10 valid rider pings and four live SSE comparisons. The one order ended DELIVERED. No provider key was needed by the test client.

| Test in execution order | HTTP | Public ms | Service ms | Request ID prefix | Observed evidence | Result |
|---|---:|---:|---:|---|---|---|
| Different customer asks about order | 404 | 60 | 3 | 295263b7 | not_found, no answer, zero plans and tools | PASS |
| Why is my order late? | 200 | 807 | 752 | 36db939f | PLACED, PAYMENT_PENDING, no ETA before payment | PASS |
| Where is my order? | 200 | 823 | 750 | c5f43f10 | READY, assigned, pickup pending, about 7 min remaining | PASS |
| When will my order arrive? | 200 | 1000 | 943 | 7e8efb71 | READY, about 9 min after moving farther from pickup | PASS |
| Has my rider picked up the order? | 200 | 1540 | 1488 | f0552ba5 | PICKED_UP, pickup confirmed, about 2 min remaining | PASS |

All four owner responses matched the order ID and current GET status, used the five-field support schema and had no-store caching. Corresponding SSE snapshots were at versions 1, 5, 5 and 6. The three estimates differed from the immediately preceding tracking ETA by 0.9, 1.0 and 1.6 seconds respectively. The checks used real order and location updates through the public API. No direct hosted SQL or Redis audit was performed.

## Exact Railway evidence

Use Railway Observability for the production environment. Select the time range above with a few seconds of margin. Run this [RailQL message filter](https://docs.railway.com/observability/railql/language-reference).

```text
logs{service=Tomato "support totals"}
```

The following are the actual Railway log messages and attributes, ordered by the application timestamp. A blank reason denotes an empty string.

```text
support totals fallback: 0 latency_ms: 3 plans: 0 provider_failures: 0 reason: reason_count: 0 requests: 1 time: 2026-12-27T11:04:14.538960093Z tools: 0
support totals fallback: 0 latency_ms: 755 plans: 1 provider_failures: 0 reason: PAYMENT_PENDING reason_count: 1 requests: 2 time: 2026-12-27T11:04:16.830286154Z tools: 2
support totals fallback: 0 latency_ms: 1505 plans: 2 provider_failures: 0 reason: reason_count: 0 requests: 3 time: 2026-12-27T11:04:29.940921994Z tools: 3
support totals fallback: 0 latency_ms: 2448 plans: 3 provider_failures: 0 reason: reason_count: 0 requests: 4 time: 2026-12-27T11:04:43.816587198Z tools: 4
support totals fallback: 0 latency_ms: 3936 plans: 4 provider_failures: 0 reason: reason_count: 0 requests: 5 time: 2026-12-27T11:04:58.393522672Z tools: 5
```

The separate `request` messages include `operation=/api/support/ask`, `request_id`, `status` and `duration_ms`. The totals lack a request ID. Compare adjacent records in one replica and deployment using timestamps, request sequence and counter deltas. The support service records cumulative counters per process. Do not subtract across restarts or replicas.

* **Successful external plan** The [adapter](../internal/support/model.go) requires an HTTP 200 tool-call response with valid function IDs. The [service](../internal/support/service.go) validates empty arguments, allowed names and matching intent before incrementing `plans`. Four authorized calls each added one plan. The delay question selected both `get_order_snapshot` and `get_delay_evidence`. Each remaining question selected `get_order_snapshot`.
* **Local execution** [Bound tools](../internal/support/tools.go) read the authenticated customer's [order and presence](../internal/tracking/reader.go). The backend renders the answer. `tools` counts read attempts, including fallback reads. The HTTP results and state comparisons demonstrate successful reads here.
* **Fallback** A failed, timed-out, malformed or mismatched provider response adds one to `provider_failures` and `fallback`, without an accepted plan. Disabled, missing or privacy-filtered provider use can increase `fallback` alone. The ownership rejection increased only request count and elapsed time. No failure was deliberately induced on Railway.
* **Timeout** Mean authorized service duration was 983.25 ms. Mean public latency was 1042.5 ms. Each service time is the increase in `latency_ms` and includes authorization checks, planning, reads and answer generation. The slowest service duration, 1488 ms, was 1012 ms below the configured provider ceiling. Retain 2500 ms for now. Provider-only latency and sustained tail behavior are **NOT VERIFIED**. Four questions do not establish a long-run timeout rate.

No billing, deployment, application, credential or infrastructure changes were made.

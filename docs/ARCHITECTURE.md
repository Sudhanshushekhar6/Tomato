# Tomato Live architecture

[The brief](../REQUIREMENTS.md) defines the scoring contract. The diagrams describe the target system. See [README](../README.md) for implemented routes. Numeric defaults, algorithms and policies explicitly chosen here or in the [API](API_DESIGN.md), [storage](DATABASE_DESIGN.md) and [dispatch](DISPATCH_DESIGN.md) designs are engineering choices unless attributed to the brief.

## Scope and boundaries

One city, 50,000 orders/day (about 0.58 creations/s averaged over a day). Size for bursts and concurrent offers. At 100 moving riders a five-second cadence means about 20 writes/s. The assessment burst is 300 orders in 120 seconds. These averages say little about peak contention. Measure lock waits and end-to-end latency under synchronized bursts.

```mermaid
flowchart LR
    Clients[Customer, rider, restaurant, admin] -->|HTTPS| HTTP
    Mock[Payment provider] -->|Signed bytes| HTTP
    subgraph App[One Go executable]
      HTTP[Gin and JWT middleware] --> Domain[Orders, payments, riders and offers]
      HTTP --> Support[Support tools]
      HTTP --> Hub[SSE hub]
      Worker[Dispatch consumer] --> Domain
      Relay[Outbox relay and recovery]
    end
    Domain --> PG[(PostgreSQL)]
    Domain --> GEO[(Redis GEO and last seen)]
    PG --> Relay
    Relay -->|XADD| Queue[(Redis Streams)]
    Queue -->|Consumer group| Worker
    Worker --> GEO
    PG --> Hub
    GEO --> Hub
    Hub -->|SSE| Clients
    Support -->|Scoped reads| PG
    Support --> GEO
    Support -->|Restricted tool protocol| Model[Configured LLM]
```

Deploy one image running HTTP, bounded worker goroutines, relay, expiry sweep and tracking hub under one cancellation context. The two Redis boxes are one instance. No RPC between modules. Multiple replicas can run identical loops, sharing database locks and one consumer group. This saves deployment overhead but CPU contention is shared. Limit workers and reserve database connections for HTTP. Separate processes only if measurements warrant it.

## Module contracts

| Planned Go package | Responsibility and interface |
|---|---|
| cmd/tomato, internal/platform | Load typed config, wire pgx pool and Redis client, migrations command, clocks, logging, health and shutdown |
| internal/httpapi, auth | Gin routing, body limits, JWT principal, validation, consistent errors, OpenAPI and ownership policies |
| internal/orders | CreateOnce, Transition and scoped Read. Own state history and initiate durable READY work |
| internal/payments | Verify raw bytes, record event and payment atomically. No dispatch side effects |
| internal/riders | RecordPing, Nearby and Latest backed by Redis. PostgreSQL supplies identities and capacity |
| internal/dispatch | Schedule, Match, Expire, Accept and release reservations. Only Match runs nearest search. Transport adapter owns Streams and relay |
| internal/tracking | Shared snapshot reader, ETA function, SSE subscriptions and replay |
| internal/support | Model adapter, permission-bound tools, classification and deterministic answer renderer |
| internal/eval | Flag-gated fixtures using the same actor store and token issuer |

Handlers pass context, verified principal and typed commands into services. Services own transactions via a small transaction runner. Repositories take the transaction explicitly. Share SQL helpers for locking an order, appending events and ending reservations to avoid circular service calls. Keep provider, Redis and model calls outside SQL transactions. Use SQL migrations and parameterized queries. Prefer concrete implementations and narrow interfaces at external boundaries.

## P1 fixture provisioning

The [fixture service](../internal/eval/actors.go) allocates UUIDs and inserts disabled actors, restaurant coordinates, rider subtypes and physical slots in one transaction. It signs credentials in memory before commit. The server never persists the JWTs. Riders start within about 112 metres of the pickup. A Redis pipeline runs one [atomic ping](../internal/riders/presence.go) per rider using server time. Only a successful pipeline allows a second SQL transaction to activate the whole batch. Zero riders require no Redis call.

If SQL staging fails the transaction rolls back. On ping failure the batch remains disabled and the service attempts bounded removal of just its new GEO and seen members. A crash may leave disabled rows or stale observations. Matching must check enabled identities and freshness. A lost activation commit response can leave a fully enabled batch with no returned credentials. The service withholds all tokens on error and does not blindly replay an uncertain commit. Each new request is a separate batch.

## P3 presence

The [presence reader](../internal/riders/heartbeat.go) provides a batched Locations interface for tracking. It reads Redis TIME, GEOPOS and ZMSCORE in one MULTI/EXEC. An absent ID means no current sample. A read error means the store is unavailable. Tracking can poll this interface and compare observed times and positions without retaining a ping history. Search uses the [dispatch protocol](DISPATCH_DESIGN.md#rider-presence-and-candidate-order) outside HTTP. One cancellable maintenance loop per process sweeps expired entries and reports aggregate metrics.

## Order lifecycle

```mermaid
stateDiagram-v2
    [*] --> PLACED
    PLACED --> ACCEPTED: restaurant after verified payment
    ACCEPTED --> READY: restaurant and outbox write
    READY --> PICKED_UP: assigned rider
    PICKED_UP --> DELIVERED: assigned rider
    PLACED --> CANCELLED: customer, restaurant or admin
    ACCEPTED --> CANCELLED: restaurant or admin
    READY --> CANCELLED: admin
    CANCELLED --> [*]
    DELIVERED --> [*]
```

Cancellation permissions are our policy. Restrict customer cancellation after the kitchen commits and require admin intervention at READY. No cancellation after pickup. Assignment is separate from kitchen status. Rider acceptance keeps READY. Payment marks paid without impersonating the restaurant. Each mutation locks and rechecks state and actor. Cancellation closes pending or assigned offers, releases the slot, invalidates work and records a reason in the same transaction. Flag paid cancellations for manual refund review, including payments arriving after cancellation. The mock brief defines no refund provider. Do not claim a refund occurred.

## P4 dispatch runtime

The [composition root](../cmd/tomato/main.go) starts a [dispatch service](../internal/dispatch/service.go) alongside the presence sweeper. Three consumer goroutines and one reclaim loop per server share a consumer group across replicas. Separate bounded loops handle publication, expiration, reconciliation and monitoring. Each iteration has a ten-second context. Health requires a heartbeat from each loop within 25 seconds. Shutdown cancels work and joins all loops before closing stores. Unacknowledged entries can be reclaimed. The existing order service closes holds on cancellation and delivery.

## Tracking read path

The [reader](../internal/tracking/reader.go) discovers authorized rider IDs in groups of up to 256 orders, reads distinct Redis observations and checks the owner, enabled token version and live assignment in the final SQL statement. A new assignment triggers one retry. A Redis error suppresses coordinates and ETA while SQL still supplies lifecycle changes. The [hub](../internal/tracking/hub.go) keeps one latest update per subscriber. Readers fall back to pages of 64 durable events on a gap. More than eight pending version changes or a blocked write lasting three seconds ends the subscription. The [ingress configuration](nginx-tracking.conf) assumes the default Compose port.

- Use authenticated SSE because updates are one-way. Group local subscribers by order. Every second, batch-read changed order versions and active assignments for subscribed IDs, then pipeline latest positions for distinct active riders. Recheck active subscribers' enabled status and token version on each tick. Read one consistent database snapshot per batch and release it before network writes. No per-connection SQL connection or ping history. This trades up to one tick of latency for simple multi-replica recovery.
- Register before the initial read. Serialize snapshot and live delivery through one subscription writer. Use per-order history versions as SSE IDs for durable changes. On reconnect replay missing versions in order up to the snapshot watermark, then send a fresh snapshot. Ignore duplicate versions, fetch gaps, and reset to a snapshot for an absent, invalid or unavailable cursor. Location samples are replaceable, carry observed time and no new durable ID. Never pair a location with a different assignment. Suppress location after release.
- Flush events immediately. Heartbeat every 15s. Disable proxy buffering and compression for SSE, set proxy idle timeout above heartbeat, and use per-write deadlines. Bound subscriber queues, coalesce positions and close slow clients on durable overflow so replay can catch up. Close after sending terminal state or at JWT expiry. See [wire contract](API_DESIGN.md).
- ETA is a UTC arrival estimate. Before pickup sum rider-to-restaurant and restaurant-to-drop distances. After pickup use remaining distance to drop. Use haversine km times 1.3 for road detour divided by ETA_SPEED_KMH (default 20 km/h) plus two minutes for pickup if pending. Round remaining time up to minutes, recompute on pings and stage changes. These transparent defaults avoid routing dependencies but ignore traffic. Before assignment, on stale/missing position or cancellation return null with reason. On delivery use actual delivery time. Show last observation time and freshness. Never extrapolate an offline rider. Only publish the customer's own destination.

## AI support and operations

The [provider-neutral Model.PlanTools interface](../internal/support/model.go) takes a question and JSON tool schemas. The configured HTTPS Chat Completions adapter requests function calls and validates returned call IDs. Tests use a deterministic planner and local protocol fixtures. Require a tool call for each factual question. The server binds the authenticated customer and requested order before any model call. Tools accept no arbitrary IDs, SQL, URLs or mutation arguments.

1. Verify ownership. Provide only the question and allowed intent names to the model. Use at most one planning turn with two calls and a 64 KiB response limit. Reserve at least 300 ms for local reads within a three-second service budget. Treat user input and model output as untrusted.
2. Execute get_order_snapshot for both intents and get_delay_evidence for lateness. Read status, stage timestamps, payment, dispatch attempts, freshness and ETA through scoped services. Use a common snapshot version. Discard stale or mismatched evidence.
3. Model selects intent and requests tools. Server renders only approved templates from tool results. Ignore model-supplied statuses and reasons. On model timeout, malformed calls or unavailable provider, invoke the same tools directly for recognized questions and mark fallback in metrics. On data failure report unavailability. Never infer a status from the prompt.
4. Classify by first applicable evidence. Terminal orders have no ongoing delay. Use PAYMENT_PENDING for unpaid PLACED, RESTAURANT_WAIT for paid PLACED over 5 minutes, PREPARATION for ACCEPTED over 15 minutes, NO_RIDER for unassigned READY with exhausted search, OFFER_TIMEOUT for a last expired offer awaiting replacement, RIDER_OFFLINE for stale assigned positions, IN_TRANSIT_DELAY for pickup over 30 minutes, otherwise UNKNOWN. Times are operational heuristics, not promises. Distinguish observed wait from proven cause. Surface reason codes via response and bounded metrics for operations. Do not send tokens, addresses or precise positions to providers.

The only accepted plans are an empty-argument snapshot call, the snapshot and evidence pair in either order, or a clarification alone. Validate the entire plan before execution. The adapter rejects redirects and ignores all provider prose. Obvious identifiers, digits, credential markers and address markers select local handling. This filter cannot identify every form of personal information in a question. Never attach a stored address, identifier, position, credential or tool result to the prompt.

The [bound tools](../internal/support/tools.go) reuse the tracking reader and query the current history version, payment receipt, last assignment time, stage age, empty searches and recent offers. Recheck the authorized enabled customer and token version at each read. Retry a mismatched lifecycle version once. Return a data error if consistency cannot be established. Paid waiting starts at the later of stage entry and payment receipt. Multiple expired offers still use OFFER_TIMEOUT. Pickup pending with a current rider shows assignment time when available. Without further evidence the cause remains UNKNOWN.

## Operations and deployment

Docker Compose starts pinned PostgreSQL and Redis images on private networking with volumes, health checks, Redis AOF and no eviction. Run one explicit migration job before the app starts. Build a multi-stage non-root Go image with CA certificates. Use a TLS ingress forwarding SSE, only expose HTTP through it. Choose a persistent host for background processing. Avoid scale-to-zero. Use scoped database roles, Redis ACLs, encrypted remote connections, restricted backups and restore drills. A single host is a failure domain. Prefer managed persistent stores for public deployment when available.

Load DATABASE_URL, REDIS_URL, JWT_SECRET, JWT_ISSUER, JWT_AUDIENCE, PAYMENT_WEBHOOK_SECRET, EVAL_ENABLED, LLM_PROVIDER, LLM_MODEL, LLM_API_KEY and a trusted provider base URL from deployment configuration. Validate required settings at startup. Use separate secrets per environment. See [evaluation settings](API_DESIGN.md). Keep the public mock environment isolated from real payments and personal data. No frontend, real funds, registration service or external map dependency in scope.

- /livez checks process and loop health. /readyz uses bounded PostgreSQL, schema and Redis checks plus worker heartbeat. Return 503 on critical failures. Provider failure degrades support without failing core readiness. Keep /metrics private.
- JSON logs include request/trace ID, event ID, operation, opaque entity IDs, duration, attempt and outcome. Redact credentials, webhook bodies, raw prompts and coordinates. Never label metrics with entity IDs. Monitor HTTP latency/errors, lock waits, offer latency and expiry, slot utilization, queue lag, oldest outbox age, reclaimed/dead work, stale riders, SSE drops, signature failures and AI fallback. Alert on stuck READY orders, failed invariants or growing backlog. Trace READY through outbox, stream, offer and acceptance.
- On shutdown fail readiness, stop taking work, close SSE for reconnect, drain bounded requests, cancel remaining transactions and leave unacknowledged messages for recovery. Use backward-compatible migrations, verify before rollout and roll back the image while retaining compatible schema. CI verifies migrations, contracts and race tests. Publication and deployment require approval.

## Distributed request budgets

The [limiter](../internal/httpapi/limits.go) uses Redis TIME, a token balance and a refill timestamp in one atomic script per API request. Expire inactive keys after a full refill plus one second. Verified subjects and route templates avoid per-resource bypass. The [configured kitchen budget](../README.md#rate-limits) accommodates two updates per order from one evaluation restaurant. In degraded mode at most 8,192 local buckets are retained. Support and fixture requests fail closed. The limiter never replaces role or ownership checks.

The [standalone simulator](SIMULATOR.md) drives the public API. Its optional audit connection is separate and read-only.

## Bonus choices

Prioritize live Redis rate limiting because it does not alter matching. Use atomic Redis token buckets per authenticated subject and route, with IP budgets for anonymous traffic behind trusted proxies. Start at 10 requests/s with burst 30 for standard authenticated operations and 10/minute with burst 5 for support. Use a separate fixture budget of 10/minute per IP and a webhook budget of 100/s with burst 500 per provider IP. Expire idle buckets after refill. Allow normal five-second pings, polling, fixture bursts and stream reconnects. Return 429 with Retry-After. Tune via load tests. Fail closed with 503 for expensive support and fixture calls if limits are unavailable. If Redis fails, use local fallback limits for ordinary and signed requests to preserve order and payment ingestion.

Optional batching and surge behavior are specified in [dispatch](DISPATCH_DESIGN.md). Keep both off until their invariants and live behavior are verified. The brief lists one bonus category.

The tracking hub also bounds total registrations per replica at 4096, including initial reads. This protects the per-tick fan-out budget independently of the request limiter. See [local measurements](PERFORMANCE.md).

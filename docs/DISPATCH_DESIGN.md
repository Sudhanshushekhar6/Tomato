# Dispatch and recovery protocol

The HTTP status handler commits READY and a durable work record. It never searches for riders, sends offers, publishes to Redis or waits for a worker. Rider acceptance is an authenticated HTTP transaction on an existing offer. Dispatch starts within seconds under healthy conditions. Finding an available rider and receiving a human acceptance are separate latencies.

```mermaid
flowchart TD
    R[Commit READY and MATCH outbox row] --> Relay[Lease due work]
    Relay --> S[Redis Stream]
    S --> W[Consumer validates generation]
    W --> G[Nearby fresh riders by distance]
    G --> L[Lock order then candidate rider]
    L --> V{Current READY work?}
    V -->|No| A[Commit no-op and acknowledge]
    V -->|Yes| C{Eligible free slot?}
    C -->|Candidate lost race| G
    C -->|Search exhausted| B[Schedule delayed next generation]
    B --> Relay
    C -->|Yes| P[Commit PENDING hold and consume work]
    P --> D{Which transition wins?}
    D -->|Before deadline| O[ASSIGNED on same slot]
    D -->|Timeout| X[EXPIRED and schedule next rider]
    X --> Relay
    D -->|Cancel| K[Close and release]
    O --> F[Release on delivery or allowed cancellation]
```

## Rider presence and candidate order

1. Verify rider JWT, ID and coordinates. Use one short Redis script with server TIME in milliseconds, GEOADD city:geo longitude latitude rider_id and ZADD city:seen now_ms rider_id. The latest received ping wins. Ignore client clocks. This stores one position per rider and avoids PostgreSQL location writes. At 100 riders expect around 20 pings/s. Reordered network samples can cause jitter.
2. Search around the restaurant pickup with GEOSEARCH city:geo FROMLONLAT lng lat BYRADIUS 5 km ASC WITHDIST. Choose a configurable 5 km initial limit for urban pickups. Avoid ANY or a fixed nearest-only cutoff that can hide eligible riders behind busy ones. Break distance ties by rider ID. Batch-check seen scores with Redis time and query enabled riders, slots, occupancy and prior round attempts in SQL. Iterate in rank order. Use progressively larger sorted prefixes in dense areas until exhausted.
3. Treat missing observations and age >= 60,000 ms as offline at read time, even between sweeps. A bounded script selects stale scores and removes those IDs from both sets atomically every five seconds. Never remove a rider on a stale client-side read. SSE uses the same freshness rule. After Redis loss, require a new ping.
4. Refresh presence immediately before reserving and before accepting. Measure monotonic time starting before the Redis call. Limit observation lifetime to the smaller of one second and the remaining freshness window. Check elapsed time after locking. Retry if the sample expires while waiting. No Redis calls under database locks. Redis failure means retry work or return 503 for acceptance. Distance and presence are sampled, so a moving rider can change rank after discovery. Database assignment and capacity remain strict. Offline status after assignment signals operations and tracking, never automatic reassignment.

The [P3 search](../internal/riders/search.go) uses DISPATCH_RADIUS_KM (default 5). Start with a sorted prefix of 32, request coordinates as well as distances, and double the prefix when too few candidates remain or a tie crosses its boundary. Each iteration queries SQL for free slots and prior attempts in one batch, then reads the eligible riders' positions and seen scores together. Skip a rider who has moved since that ranking. Never return partial results on a store error. The [maintenance loop](../internal/riders/heartbeat.go) removes at most 256 stale entries per tick. Backlogs affect storage reclamation only. The [matcher](../internal/dispatch/match.go) samples again before locking, checks distance and validates the observation lifetime after waiting. It rechecks physical slots and earlier attempts under the rider lock.

## Durable work and delivery

Use one Redis stream dispatch:match, group dispatchers and unique consumer names per process. One work type is sufficient. Delay scheduling resides in SQL, so there is no per-offer goroutine or Redis keyspace notification dependency.

- **Schedule.** Under the order lock increment dispatch_generation, insert a unique MATCH row with due_at and next_publish_at, and commit with the state change. Payload sent to Redis is outbox ID, order ID, generation and trace ID. Only PostgreSQL supplies authoritative fields. A new generation invalidates all old messages.
- **Relay.** Every 250 ms claim a bounded due page using FOR UPDATE SKIP LOCKED in a short transaction. Set a token and five-second lease. XADD after commit. On success set published_at and defer next publication by 30s conditional on token and outstanding state. On failure back off with jitter from 1s up to 30s. Crashes before publication release by lease expiry. Crashes after publication can duplicate. Republish unconsumed work even if previously published to cover stream loss.
- **Consume.** Create the group from 0 if absent, use XREADGROUP with bounded concurrency, and [XAUTOCLAIM](https://redis.io/docs/latest/commands/xautoclaim/) idle pending entries after 30s (well above the intended handler timeout). Check the durable row before search and again under locks. Commit the offer, replacement work or stale no-op together with consumed_at. XACK only after durable disposition. Missing, consumed, dead or obsolete rows cannot reserve slots. A crash after commit before XACK therefore has no second effect. Never use Redis delivery IDs as business dedupe keys.
- **Failure.** Roll back transient failures and leave unacknowledged for reclaim or outbox retry. Track errors and attempts durably. Do not exhaust valid work during dependency outages. After five repeated deterministic payload failures quarantine the row with dead_at and error code, alert, then acknowledge. Quarantine malformed stream entries lacking a valid row ID separately with redacted diagnostics. Operator replay under order lock validates eligibility, fixes the cause and creates a fresh generation. These are operational defaults.
- **Reconcile.** Every ten seconds check indexed READY orders with neither live hold nor outstanding current work. Recheck under order lock and schedule missing work unless explicitly quarantined. Alert on quarantine and lag. Recreate a missing group and resume relay after Redis loss. Trim acknowledged entries conservatively below the oldest pending and delivered boundary, retaining SQL work as the recovery source. Never indiscriminately trim pending entries.

### Runtime bounds

Each relay page contains up to 32 leases. Redis publication is pipelined. The relay acknowledges the page using a pgx batch of individually fenced updates sorted by outbox UUID. A failed batch leaves unacknowledged leases recoverable. Each consumer reads one message at a time. A separate loop scans up to 16 idle messages per second with a continuing XAUTOCLAIM cursor. Expiry and reconciliation pages contain at most 64 rows. The ten-second monitor samples lag and trims below the oldest pending ID, or the last delivered ID when the pending list is empty, in a single Redis script. It skips trimming when the configured group is not the sole group. Successful delivery to the stream never clears outstanding SQL work.

A missing rider produces one NO_RIDER history entry on the first failed round. Repeated misses do not advance the history version. A subsequent hold clears empty_searches and records SEARCH_RESUMED. An ASSIGNED event records the rider on acceptance. Operator recovery uses [replay-match](../README.md#dispatch-operations) after correcting the cause.

## Reservation transaction

A slot is one unit of capacity. Both pending offers and accepted deliveries consume it. This conservative choice can temporarily reduce utilization, but prevents an offered rider from winning more simultaneous accepts than they can carry.

1. Obtain candidates outside the transaction. For each candidate start a short READ COMMITTED transaction. Lock the order FOR UPDATE, verify current generation, READY, payment, no live offer, no prior acceptance and outstanding MATCH. Handle stale work as a committed no-op.
2. Lock the rider row FOR UPDATE. Recheck enabled status, observation lifetime, prior attempts in this search round and an unused rider_slots row. Read occupancy in a fresh statement after waiting for the rider lock. If full, roll back and try the next candidate. On lock timeout retry from fresh observations. Never accumulate rider locks across the search.
3. Insert one PENDING offer against that slot using a single PostgreSQL clock_timestamp() reading after locks for issued_at and expires_at = issued_at + 30 seconds. Record attempt and consume work in the same transaction. Pending offers are visible through polling only after commit. [Unique indexes](DATABASE_DESIGN.md) backstop bugs or parallel transactions. On a uniqueness race roll back and reload state before deciding to retry.
4. If the candidate list is exhausted, perform the same order and generation checks, record a structured no-match outcome for support, consume this row and schedule a delayed MATCH atomically. Store the outcome in an order event with a new version when the reason changes. Use outstanding work and latest offer state for detailed evidence. Avoid emitting repeated identical customer events.

Keep the order READY indefinitely if supply is unavailable. Retry with jittered 2, 4, 8 then at most 15 second waits using orders.empty_searches as the consecutive miss counter. Advance the round only on exhaustion, allowing prior riders again after all alternatives were tried. Increment empty_searches atomically on each miss and reset it on reservation. Bound the delay and alert on sustained waits. Never invent a rider or silently drop work.

## Acceptance, expiry and release

**Accept.** Match JWT subject, path rider and offer owner. Read immutable offer reference to find the order. For a still-pending offer obtain a presence sample. Lock order, rider and offer in that order. Recheck every relationship and state. A duplicate of the same ASSIGNED offer returns the current order without another write. A closed offer returns 409. For a pending offer require READY, active rider, fresh observation and ownership of the reserved slot.

Use a conditional update from PENDING with a single fresh database wall-clock sample taken after locking. The predicate is decision_time < expires_at. Persist that same value as accepted_at. Transaction start time or HTTP arrival time could incorrectly admit a blocked request. At exactly 30 seconds or later reject with 409, even when the sweep is behind. If still pending and due, close and schedule as in expiry, committing before responding with the conflict. A previously committed success retried after the deadline is not a new acceptance. On success change the same hold to ASSIGNED, append an assignment event and commit. No new slot and no separate assignment counter.

**Expire.** Every 500 ms find a bounded page of due PENDING IDs using the expiry index without locking offers first. For each, lock the order (skip busy orders), then rider and offer. Re-read state and time. If still due set EXPIRED and closed_at. If still READY schedule an immediate new generation in the same search round so the next nearest untried rider gets priority. A redundant sweeper sees closed state and does nothing. Polling excludes overdue offers independently.

**Release.** Pickup retains ASSIGNED. Delivery closes as COMPLETED. An allowed cancellation closes PENDING or ASSIGNED as CANCELLED. Use the same lock order and update order, reservation and event atomically. Cancelled work becomes stale. An already assigned order never returns to the candidate queue.

| Race | Why it is safe |
|---|---|
| Two workers, one order | Order lock and generation check serialize work. Unique live and historical acceptance indexes prevent a second winner |
| Many orders, one rider | Rider lock serializes slot selection. FK limits available slots and partial uniqueness forbids sharing a live slot |
| Timeout versus accept | Same locks, complementary deadline predicates and one conditional state transition |
| Cancel versus pickup | Whichever commits first changes the next guard. Cancellation cannot undo pickup |
| Duplicate payment, READY request or stream delivery | Unique payment keys, legal transition check and consumed generation respectively |

## Optional routing policies

**Two-order batching.** Behind a flag, allow the nearest eligible rider with exactly one assigned, unpicked order to receive a second same-restaurant offer when two slots exist. Require both drops in a compatible direction, estimated detour <= 5 minutes versus direct delivery and no third stop. Evaluate both drop permutations, choose the smaller total distance and store a route ID with ordered stops in an optional routes and route_stops migration (unique active order membership and route/position). Revalidate both orders under sorted order locks before rider lock, including at acceptance. If the first pickup has occurred, invalidate the paired offer and retry ordinary matching. Pickup of either order while a pair is pending must follow the same lock protocol or defer pairing validation to acceptance. Recompute remaining stops on cancellation/delivery and use remaining legs for ETA. No other customer details in tracking. This is additional work beyond simply allowing capacity two.

**Surge-aware assignment.** Behind a separate flag, calculate per-zone READY backlog per free fresh slot every 10s, guarding zero supply. When the ratio exceeds 2 for two samples, prioritize older due work in that zone and expand the search radius to 8 km after normal candidates are exhausted. Keep nearest-first ranking and deadlines. Cap consecutive priority batches to avoid starving other zones. On stale inputs use normal matching. No change to prices. Test both policies separately and together before enabling.

### P8 policy details

Both controls default to false. Use the same environment on all replicas. Set BATCHING_ENABLED=true to consider a rider with one unpicked assignment. Empty riders stay eligible. The candidate filter skips pending holds, picked-up work and two live orders. The match transaction discovers a possible partner before locking and locks the two UUIDs in ascending order, then the rider. It rechecks the live slot set and both READY rows. A changed candidate is skipped. An order can belong to only one plan over its lifetime, so an unpicked survivor of a closed pair cannot accumulate further detours. A proposal keeps its own deadline and slot. Its immutable paired_order_id references the first order. Acceptance on any replica takes the same order locks before the rider and offer locks, rechecks the plan and creates the route and both stops in the assignment transaction. A pickup or cancellation that wins before acceptance invalidates the proposed pair. On attempted acceptance the worker closes that offer, schedules a new generation in the same transaction and returns the existing 409. Polling hides stale proposals. The expiry loop also rechecks and releases them on its next pass without waiting for acceptance. A proposal that remains compatible has the ordinary 30-second deadline. Disabling new proposals does not abandon in-flight work.

For a common restaurant and identical frozen pickup P, use haversine distances a = PA, b = PB and d = AB. Require d ≤ 2 km and d² ≤ a² + b² − ab (approximately a 60° cone). Compare a + d against b + d. Put the nearer destination first, retaining the first assignment on ties. Reject the pair when (min(a,b) + d − max(a,b)) × 1.3 × 60 / ETA_SPEED_KMH exceeds five minutes. The first destination has zero extra distance. This is a bound on modeled travel only. There is no wait for a second checkout. Rider actions remain independent and the route is advisory. The second ETA includes the first destination until release, including on an unchanged GPS sample. Closing either order releases both route memberships under the rider lock and leaves the other slot and order untouched. A delivered or cancelled stop cannot remain in the estimate.

Set SURGE_ENABLED=true to sample unassigned READY orders, including pending offers, and unused physical slots of fresh enabled riders by 0.05° latitude/longitude cells. A positive backlog with zero free slots counts as overload. Otherwise the threshold is strictly more than two orders per slot. Two consecutive ten-second observations turn it on. One normal reading, a failed read or a sample aged 20 seconds disables the preference. Sampling is advisory and local to each worker process. It bounds each scan to 10,000 zones and 10,000 available riders and pipelines positions in groups of 256. Oversize inputs fall back to normal matching. Cells approximate areas and can split nearby demand at their boundaries.

Two of every three relay claims may favor hot-zone READY work by oldest status_since. The third uses the normal due-time index. Claims still lock only outbox rows with SKIP LOCKED. Search beyond the configured radius is allowed only after local exhaustion, up to 8 km when the configured radius is smaller. Ordinary nearest-first ordering, prior-attempt checks, capacity, deadlines, retry policy, prices and lifecycle are unchanged. The signal deliberately measures physical slots, so compatibility can make effective supply lower. Replica-local differences can affect priority but never authorize a reservation.

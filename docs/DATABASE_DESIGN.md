# Authoritative data model

PostgreSQL is the source of truth for business state. Redis holds latest observed positions, work delivery and optional traffic limits. No distributed commit. Store UTC timestamptz, UUID entity keys, bigint money in one configured currency's minor units, and checked text values for evolving enums. Fields are required unless marked ?. Use restrictive foreign keys, immutable IDs and created_at on business records. No cascading deletes of history.

```mermaid
erDiagram
    ACTORS ||--o| RESTAURANTS : owns
    ACTORS ||--o| RIDERS : identifies
    ACTORS ||--o{ ORDERS : customer
    RESTAURANTS ||--o{ ORDERS : prepares
    RIDERS ||--|{ RIDER_SLOTS : has
    RIDER_SLOTS ||--o{ OFFERS : reserves
    ORDERS ||--o{ OFFERS : receives
    ORDERS ||--|| CREATE_KEYS : deduplicates
    ORDERS ||--o| PAYMENTS : settles
    ORDERS ||--|{ ORDER_EVENTS : records
    ORDERS ||--o{ OUTBOX : schedules
```

## Tables and constraints

[Migration 002](../internal/platform/migrations/002_business.sql) adds the ten business tables. Stored constant role columns allow composite foreign keys to enforce rider, restaurant and customer identity at the database boundary. A deferred reference from each rider to slot 1 prevents zero capacity at commit. Insert the rider and slots 1 through N in the same transaction. Capacity remains the count of slots. Full backups must restore the data before adding foreign keys, as with a complete custom-format pg_dump and pg_restore. History triggers protect creation results, events, payment evidence, fixed identity fields and recorded acceptances. Service transactions remain responsible for legal lifecycle edges.

| Table | Keys, data and rules |
|---|---|
| actors | id PK, role in customer/restaurant/rider/admin, enabled boolean, token_version integer. Actor provisioning is trusted. Check role for subtype creation and customer references in the service |
| restaurants | actor_id PK FK actors, lat/lng double precision. Pickup point is copied to orders so a move cannot reroute existing deliveries |
| riders | actor_id PK FK actors. Rider subtype separates assignment references from other roles |
| rider_slots | PK (rider_id FK riders, slot_no positive integer). Create exactly N slots in the rider provisioning transaction. Capacity is their count. No runtime capacity editing or duplicate counter |
| orders | id PK, customer_id FK actors, restaurant_id FK restaurants, pickup_lat/lng, drop_lat/lng, total bigint > 0, status checked against [lifecycle](ARCHITECTURE.md), version bigint >= 1, status_since, dispatch_generation bigint default 0, search_round integer default 1, empty_searches integer default 0, cancel_reason?, delivered_at?. Require reason exactly for CANCELLED and delivered_at exactly for DELIVERED. Unique (customer_id,id) for ownership FK and (id,total) for amount FK |
| create_keys | PK (customer_id, key), fingerprint bytea, order_id unique, response_json jsonb, response_status. Deferred composite FK (customer_id,order_id) to orders. Allows a key claim before inserting the winning order |
| payments | event_id text PK, order_id unique, amount, signed_at, received_at, raw_digest, review_required boolean. FK (order_id,amount) to orders(id,total). A row means verified success. One mock success per order. Only the review flag may change |
| offers | id PK, order_id FK orders, (rider_id,slot_no) FK rider_slots, search_round, state, issued_at, expires_at, accepted_at?, closed_at?. States PENDING, EXPIRED, ASSIGNED, COMPLETED, CANCELLED. Unique (order_id,search_round,rider_id). Require expires_at = issued_at + 30 seconds, accepted_at within [issued_at, expires_at), accepted_at required for ASSIGNED/COMPLETED and absent for PENDING/EXPIRED. Preserve accepted_at on cancellation. closed_at only and always for terminal offer states |
| order_events | PK (order_id FK orders, version), kind, status, occurred_at, actor_id? FK actors, payload jsonb. Immutable customer-safe snapshots for replay, including assignment changes. Exclude credentials, other customers and raw pings |
| outbox | id UUID PK, order_id FK orders, generation, kind MATCH, due_at, next_publish_at, attempts default 0, lease_token?, lease_until?, published_at?, consumed_at?, dead_at?, last_error_code?, trace_id. Unique (order_id,generation). Dead and consumed are mutually exclusive. Publish initially at due_at |

Coordinate checks on both stores' inputs require finite latitude within ±85.05112878 and longitude within ±180 for [Redis GEO compatibility](https://redis.io/docs/latest/commands/geoadd/). Use named constraints and map specific violations to domain errors. Check valid role, state transitions, payment gates and actor permissions in transactions. SQL checks alone cannot authorize an actor or prove legal history.

[Migration 003](../internal/platform/migrations/003_dispatch.sql) separates consecutive publication failures from deterministic payload failures. The relay increments attempts when leasing and resets publish_failures after successful publication. A fifth payload failure sets dead_at. The dispatch_quarantine table stores only stream ID, reason and database time for unidentifiable entries. Replaying a dead generation preserves its evidence. No slot, acceptance or historical constraints change.

## Indexes beyond primary and unique keys

| Index | Purpose |
|---|---|
| UNIQUE offers(order_id) WHERE state IN ('PENDING','ASSIGNED') | One live reservation per order |
| UNIQUE offers(rider_id,slot_no) WHERE state IN ('PENDING','ASSIGNED') | One occupant per physical slot including pending holds |
| UNIQUE offers(order_id) WHERE accepted_at IS NOT NULL | At most one historical acceptance, even after release |
| offers(expires_at,id) WHERE state='PENDING' | Due expiry scan |
| offers(rider_id,expires_at) WHERE state='PENDING' | Offer polling |
| offers(order_id,issued_at DESC), offers(rider_id,slot_no) | Attempt history and slot FK lookups |
| orders(restaurant_id,status,created_at), orders(customer_id,created_at DESC) | Kitchen and ownership queries |
| orders(status_since,id) WHERE status='READY' | Reconciliation and oldest wait |
| outbox(next_publish_at,id) WHERE consumed_at IS NULL AND dead_at IS NULL | Bounded relay scan |

A timestamp passing does not update an index. An expired PENDING row still reserves capacity until explicitly closed. Polling and acceptance check the deadline independently. The expiry worker frees the slot. Avoid time-dependent partial predicates.

## Transaction boundaries

[InTx and LockRows](../internal/platform/tx.go) use up to three attempts, a 750 ms lock timeout and a three-second statement timeout. Only SQLSTATE 40001 and 40P01 trigger whole-transaction retries. Supply all known IDs in a single lock set, then recheck ownership and state in the same transaction.

Use READ COMMITTED, explicit [row locks](https://www.postgresql.org/docs/current/explicit-locking.html), short timeouts and bounded jittered whole-transaction retries on deadlock or serialization failure. Lock existing order first, rider second, offer third, then related outbox row. For multiple entities sort IDs within each class. Relay leases only outbox rows and commits before publishing. Never hold a candidate list lock across Redis I/O. Re-read predicates after acquiring locks. On uncertain commit, recover from stored state and unique keys.

**Creation.** Validate typed command and normalize to a deterministic encoding of restaurant, total and destination, treating equivalent numeric representations consistently. Hash with SHA-256. Generate order UUID and initial response, then INSERT create_keys ON CONFLICT DO NOTHING RETURNING inside the transaction. A competing insert waits. On conflict issue a new SELECT for the committed key, compare fingerprints and return stored original status/body or 409. On win insert PLACED, immutable pickup snapshot and version 1 event. Commit all or none. A rollback leaves no key. Retain keys for the order lifetime to prevent delayed duplicates.

**Status and assignment.** Lock and revalidate principal, state, payment and assignment. Update status_since only on stage change. Increment version and append one event in the same transaction for each visible change. READY also advances generation and inserts MATCH. Acceptance sets ASSIGNED on the reservation itself. Pickup retains the slot. Delivery sets COMPLETED. Cancellation retains audit fields and ends any live reservation, advances generation and flags existing payments for review. The [dispatch protocol](DISPATCH_DESIGN.md) covers races and retry work.

**Payment.** After authentication of bytes, lock order, validate total, insert payment with conflict handling and append a paid event. On conflict reject replay with no new event. Late cancelled payments are recorded for review only. Concurrent acceptance sees either the committed payment or fails its gate. Never hold a lock while calling an external provider.

## Redis and retention

Use one city namespace for GEO and seen-time sorted sets, a separate dispatch stream and consumer group, and expiring limiter keys. [Dispatch](DISPATCH_DESIGN.md) defines atomic scripts and recovery. Redis loss must never erase capacity, payment, assignment or durable work. Position availability recovers with pings.

Keep history and dedupe records throughout evaluation. Monitor index sizes and autovacuum, page through old consumed outbox rows for later archival only once recovery no longer needs them. Never trim unprocessed database work. Establish a privacy retention window before using real data. Verify plans with EXPLAIN on representative fixtures and test backup restore plus migrations from empty and previous schema.

## P8 optional routes

[004_routes.sql](../internal/platform/migrations/004_routes.sql) runs even when flags are off. An immutable nullable offers.paired_order_id is the proposed companion. A partial unique index permits one pending proposal per companion. Routes have at most one active row per rider. Each successful pair inserts positions 1 and 2 in route_stops. A composite key, position check, distinct order constraint and unique lifetime membership index prevent duplicate or third stops. The existing offers and rider_slots constraints still own physical capacity and assignment history. Closing a route timestamps both memberships without deleting history. See [the protocol](DISPATCH_DESIGN.md#p8-policy-details).

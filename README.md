# Tomato Live

[Open the interactive API console](https://tomato-production-323f144a.up.railway.app/docs) · [Try one delivery](#how-to-test-the-live-application) · [See measured results](#testing-and-performance)

## Project overview

Tomato Live is a food delivery backend designed for **50,000 orders per day in one city**. When a restaurant marks an order ready, a background worker offers it to the nearest online rider with capacity. Database constraints prevent double assignment and overbooking, even when workers compete. Customers can track the rider, see an estimated arrival time and ask questions grounded in their order records.

## Live deployment

| Railway endpoint | What to expect |
|---|---|
| [Interactive API console](https://tomato-production-323f144a.up.railway.app/docs) | Run the full workflow in Swagger UI from a browser. No installation required. |
| [OpenAPI specification](https://tomato-production-323f144a.up.railway.app/openapi.json) | OpenAPI 3.0.3 with request schemas, examples and error responses |
| [Readiness check](https://tomato-production-323f144a.up.railway.app/readyz) | HTTP 200 with `{"status":"ready"}` when the schema, stores and workers are ready |

Use **synthetic data only**. The assessment environment issues test credentials and accepts mock payments. Keep tokens private and leave personal information out of support questions.

## Technology stack

| Technology | Responsibility |
|---|---|
| Go and Gin | One service runs the HTTP API, dispatch workers and tracking hub. |
| PostgreSQL | Stores orders, payments, rider slots, offers, event history and durable dispatch work. |
| Redis | Provides GEO search, heartbeats, Streams and shared rate limits. |
| JWT and Server-Sent Events (SSE) | JWT authenticates actors. SSE streams authorized order updates to customers. |
| Gemini | Selects read-only tools through a Chat Completions adapter. Go validates the calls and renders the answer. |
| Docker and Railway | Compose runs the local stack. Railway hosts the backend, PostgreSQL and Redis. |

## System architecture

```mermaid
flowchart TD
    Clients[Customers and restaurants] --> API[Go / Gin API]
    Riders[Riders] --> API
    API -->|Orders and payments| DB[(PostgreSQL)]
    API -->|Rider pings| Redis[(Redis GEO and Streams)]
    DB -->|READY| Outbox[Transactional outbox]
    Outbox -->|Relay| Redis
    Redis -->|Match work| Worker[Async dispatch worker]
    Worker -->|Reserve slot| DB
    DB -->|Order events| Track[SSE tracking]
    Redis -->|Positions| Track
    Track --> Live[Customer status and ETA]
    API --> Support[AI support]
    Support <-->|Tool plan| Gemini[Gemini]
    Support -->|Scoped reads| DB
```

## Key features

- **Access and retries.** Customer, restaurant, rider and admin roles have resource-level checks. Order creation is idempotent per customer and key.
- **Payments and lifecycle.** A verified HMAC-SHA256 webhook for the exact total unlocks acceptance. The lifecycle is `PLACED → ACCEPTED → READY → PICKED_UP → DELIVERED`. With a reason, the customer can cancel at `PLACED`, the restaurant through `ACCEPTED` and an admin through `READY`.
- **Dispatch.** Pending offers reserve capacity. Expiry releases the slot and schedules another search. Accepting an offer assigns the rider while the order stays `READY`.
- **Tracking and support.** Customers see live positions and approximate ETAs. Support uses the same order and presence data to explain observed delays.
- **Bonus features.** Redis-backed rate limiting is enabled by default. Optional batching pairs two compatible orders from one restaurant. Surge-aware matching prioritizes older work under pressure and can widen an exhausted search. Both routing options default to off.

## How to test the live application

Open [Swagger UI](https://tomato-production-323f144a.up.railway.app/docs) in one tab. Expand an operation, select **Try it out**, edit the inputs and select **Execute**. Opening a POST-only URL in the address bar sends GET and returns **405 Method Not Allowed**. Swagger sets `Content-Type: application/json` for JSON bodies.

### Create actors and place an order

1. **Public · Generate actors.** Under **Evaluation**, execute `POST /api/eval/actors`. Expect **200**.

   ```json
   {
     "riders": 1,
     "restaurants": 1,
     "customers": 1,
     "near": {"lat": 12.97, "lng": 77.59},
     "rider_capacity": 2
   }
   ```

2. **Find the credentials.** In the actual **Response body**, expand or read the first object in each array. Replace placeholders such as `<restaurant_id>` below with the returned values, keeping the JSON quotes.

   | Actor | ID | JWT |
   |---|---|---|
   | Customer | `customers[0].id` | `customers[0].token` |
   | Restaurant | `restaurants[0].id` | `restaurants[0].token` |
   | Rider | `riders[0].id` | `riders[0].token` |

3. **Authorize as Customer.** Click **Customer** under **Use token**. The role buttons switch to the first actor of each type. Alternatively, click **Authorize**, paste the raw JWT without `Bearer` and confirm. Swagger sends `Authorization: Bearer <JWT>`. Log out in that dialog to switch manually. Tokens expire after **one hour**.

4. **Customer · Create the order.** Execute `POST /api/orders` with header `Idempotency-Key: demo-001`. Expect **201** with `status: PLACED` and `total: 100` in minor currency units. Copy the response `id` as `<order_id>`. Repeat unchanged to get **201** with the same ID. Changing the body under the same key returns **409**.

   ```json
   {
     "restaurant_id": "<restaurant_id>",
     "total": 100,
     "dropoff": {"lat": 12.98, "lng": 77.60}
   }
   ```

### Pay and dispatch

5. **Mock provider · Pay.** Execute `POST /api/payments/webhook` with `X-Signature: auto`. No JWT is required. Replace both occurrences of `<order_id>`. Keep the `payment-` prefix for a unique event ID. Swagger signs the exact body with the public assessment value. Expect **200** with `{"received":true}`. Replaying the payment returns **409**.

   ```json
   {
     "id": "payment-<order_id>",
     "type": "payment.succeeded",
     "data": {"order_id": "<order_id>", "amount": 100}
   }
   ```

6. **Restaurant · Accept.** Click **Restaurant**. For this and every status change, use `POST /api/orders/{id}/status` with the **order ID** in `id`. Send `{"status":"ACCEPTED"}`. Expect **200**. Unpaid orders return **409**.

7. **Rider · Set up movement.** Open **Rider movement** above the API list. From step 1, paste `riders[0].id` into **Rider ID** and `riders[0].token` into **Rider JWT**. Use both fields from the same rider.

8. **Rider · Start movement.** Set **Latitude** to `12.97` and **Longitude** to `77.59`. Click **Start movement**. Expect **204** per ping, immediately and every **five seconds** for up to 60 updates. The rider goes offline after **60 seconds** of silence. Keep movement running while switching roles.

9. **Restaurant · Queue dispatch.** With **Restaurant** selected, send `{"status":"READY"}` to the status operation. Expect **200**. Have the rider ID ready for the next step.

10. **Rider · Claim the offer within 30 seconds of issuance.** Switch to **Rider**.

    - Execute `GET /api/riders/{id}/offers` with the **rider ID**. Expect **200**. If `offers` is empty, wait a moment and execute again.
    - Find your `order_id` and copy its `offer_id` into `offerId` on `POST /api/riders/{id}/offers/{offerId}/accept`. Use the same rider ID and an **empty body**. Expect **200** with `READY`. An expired offer returns **409**. Poll for a fresh offer.

### Track and deliver

11. **Customer · Connect.** Open **Live tracking**. Enter the order ID and `customers[0].token` in **Customer JWT**. Leave **Last-Event-ID** empty and click **Connect**. Expect **200** and a snapshot. The panel keeps its starting token when you switch roles.

12. **Assigned rider · Pick up.** Select **Rider** and send `{"status":"PICKED_UP"}` to the status operation. Expect **200**. Watch the status, coordinates and estimated arrival change. Reconnect with the retained **Last-Event-ID** to replay order events and refresh the location.

13. **Customer · Ask support.** Switch to **Customer**. Execute `POST /api/support/ask`. Expect **200** with `order_id`, `status`, `answer`, `delay_reason` and `eta`. Try “Why is my order late?”, “When will my order arrive?” or “Has my rider picked up the order?” too.

    ```json
    {"order_id": "<order_id>", "question": "Where is my order?"}
    ```

14. **Assigned rider · Deliver.** Switch to **Rider**. Send `{"status":"DELIVERED"}` to the status operation. Expect **200** and a terminal tracking event.

15. **Customer · Verify.** Switch to **Customer** and execute `GET /api/orders/{id}` with the order ID. Expect **200**, the same ID, `status: DELIVERED` and `total: 100`.

16. **Clean up.** Click **Stop** in **Rider movement**. Tracking closes on delivery. Click **Disconnect** if still connected, then reload to clear the credentials.

## API reference

| Method and path | Purpose | Authorization |
|---|---|---|
| `POST /api/eval/actors` | Issue test IDs and JWTs | Public in evaluation mode |
| `POST /api/orders` | Place or replay an order | Customer + `Idempotency-Key` |
| `GET /api/orders/{id}` | Read current state | Owner, order restaurant, assigned rider or admin |
| `POST /api/orders/{id}/status` | Advance or cancel | Restaurant, assigned rider, owner or admin per [transition rules](docs/API_DESIGN.md#routes) |
| `POST /api/payments/webhook` | Record payment | Provider `X-Signature` |
| `POST /api/riders/{id}/location` | Send `{"lat":12.97,"lng":77.59}` | Same rider |
| `GET /api/riders/{id}/offers` | List pending offers | Same rider |
| `POST /api/riders/{id}/offers/{offerId}/accept` | Convert a reservation to an assignment | Offered rider |
| `GET /api/orders/{id}/track` | Stream events, optionally resume with `Last-Event-ID` | Customer owner |
| `POST /api/support/ask` | Ask about an order | Customer owner |
| `GET /livez` | Check process and worker liveness | Public |
| `GET /readyz` | Check readiness | Public |
| `GET /openapi.json` | Download the specification | Public |
| `GET /docs` | Open Swagger UI | Public |

## Local development

Use Docker Desktop in Linux container mode or Docker Engine with Compose v2. The [Compose stack](compose.yaml) builds Go 1.27.5, starts PostgreSQL 17.6 and Redis 7.4.5, and runs migrations before the API. No host Go installation is required.

From the repository root, create a private `.env` once. This PowerShell example fills the four blank passwords and secrets in [the template](.env.example) with independent random hex values.

```powershell
if (Test-Path .env) { throw "Keep your existing .env" }
Get-Content .env.example | ForEach-Object {
    if ($_ -match '(_PASSWORD|_SECRET)=$') {
        $bytes = New-Object byte[] 32
        [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
        $_ + [BitConverter]::ToString($bytes).Replace('-', '')
    } else { $_ }
} | Set-Content -Encoding ascii .env
```

For the browser walkthrough **only on an isolated test stack**, set `EVAL_ENABLED=true` and replace `PAYMENT_WEBHOOK_SECRET` with the [public assessment value](docs/API_DESIGN.md#post-apipaymentswebhook) in `.env`. Local support defaults to the grounded fallback.

```sh
docker compose config --quiet
docker compose up --build -d --wait
docker compose ps -a
```

Open [local Swagger UI](http://127.0.0.1:8080/docs). Stop with `docker compose down` to retain data. See [environment settings](docs/RAILWAY_ENV.md) and the [Railway runbook](docs/RAILWAY.md) for deployment.

For unit and race checks, install Go 1.27.5 with CGO and a C compiler on a supported host. Use a fresh Compose project name for integration tests.

```sh
go vet ./...
go test ./...
go test -race ./...
docker compose -p tomato-test run --rm --build integration
docker compose -p tomato-test down
```

See the [browser smoke test](docs/TESTING_STRATEGY.md#browser-smoke) and [simulator guide](docs/SIMULATOR.md) for reproducible local checks.

## Engineering decisions

- **PostgreSQL owns correctness.** Ordinary dispatch locks the order before the rider. Unique constraints enforce one acceptance per order and one active hold per physical slot. PostgreSQL checks the deadline after locking, so late acceptance fails even if cleanup is delayed.
- **The transactional outbox closes the dispatch loop.** `READY` and dispatch work commit together. A relay publishes to Redis Streams. Workers recheck eligibility and acknowledge after durable processing. Retries and reconciliation recover lost or repeated notifications.
- **Redis handles frequent updates.** A script updates GEO position and heartbeat together. Workers rank nearby riders by distance and check capacity in PostgreSQL.
- **SSE avoids repeated status polling.** The stream starts with a snapshot on first connection. Order events support replay. Position and ETA refresh from current data.
- **AI tools are read-only.** The backend authorizes each tool against the customer and order, validates the model's plan and renders answers from the results. Provider failure triggers local handling. HTTP 200 alone cannot establish Gemini use.

[Architecture](docs/ARCHITECTURE.md) · [Schema](docs/DATABASE_DESIGN.md) · [Dispatch protocol](docs/DISPATCH_DESIGN.md) · [Requirements coverage](docs/REQUIREMENTS_TRACEABILITY.md)

## Testing and performance

### Local benchmarks

Selected [revised runs](docs/PERFORMANCE.md#revised-p8-matrix) used Docker Desktop, 100 moving riders, two slots each and compressed delivery times. Assignment latency runs from `READY` to offer acceptance. Throughput counts assignments within the window. Final delivery time includes the remaining work after cutoff.

| Profile | Assigned by cutoff | Delivered by cutoff | Assignments/s | p95 assignment | Final deliveries |
|---|---:|---:|---:|---:|---:|
| [Ordinary, 10 s](docs/results/p8r-off-a2.json) | 182/200 | 125 | 18.20 | 1,245 ms | 200 in 14.105 s |
| [Ordinary, 120 s](docs/results/p8r-off-b.json) | 299/300 | 291 | 2.49 | 1,179 ms | 300 in 123.421 s |
| [Batching and surge, 120 s](docs/results/p8r-both-b.json) | 300/300 | 291 | 2.50 | 1,187 ms | 300 in 123.409 s |

Across all four revised 120-second configurations, **163 SQL audits found zero invariant violations**, including duplicate assignments, overlapping reservations and capacity breaches. All 1,200 orders reached delivery after drain. The [full report](docs/PERFORMANCE.md) includes failed attempts, contention and burst results.

### Railway verification

- [Public workflow](docs/P9C_VERIFICATION.md) — 98 checks passed across five synthetic orders. Four were delivered and one was cancelled. Request p95 was 251 ms across 130 requests, including intentional rejections.
- [External support verification](docs/P9D_VERIFICATION.md) — with Gemini configured, logs recorded four accepted tool plans, five scoped reads, zero provider failures and zero fallbacks. A different customer's request returned 404.

## Deployment limitations

- [Railway Free](https://docs.railway.com/pricing/plans) allows up to 1 vCPU and 0.5 GB RAM per service. The public deployment has **no verified 200- or 300-order load result**. The daily volume is a design target.
- PostgreSQL has persistent storage. The deployed Redis service has no persistent volume. A reset can clear presence, queues and rate-limit counters. PostgreSQL retains assignments and pending work. Riders must ping again. Recovery was tested locally.
- The shared assessment environment can return **429**. Respect `Retry-After`. An interrupted stream can reconnect with its last durable event ID. ETA is an estimate based on distance and configured speed.

# Tomato Live

P0 provides the Go/Gin server, migrations, Redis client and health checks. P1 adds the [business schema](docs/DATABASE_DESIGN.md), JWT authentication, role and ownership checks, admin CLI and optional actor fixtures. P2 implements orders, payment verification and durable READY work. P3 adds authenticated rider positions, freshness and ranked candidate search. P4 runs asynchronous dispatch, rider offers, acceptance and recovery. P5 adds live tracking, replay and estimated arrival times. P6 answers customer questions from authorized order and dispatch records. P7 adds a seeded [HTTP simulator](docs/SIMULATOR.md) and distributed rate limiting. P8 adds opt-in two-stop routes and surge-aware matching. See the [assessment brief](REQUIREMENTS.md) and [API design](docs/API_DESIGN.md).

## Railway deployment preparation

See the [Railway runbook](docs/RAILWAY.md), [environment reference](docs/RAILWAY_ENV.md), [sanitized service template](deploy/railway.env.example) and [PowerShell checks](scripts/railway-smoke.ps1). The local image was exercised with fresh private stores. Public deployment, hosted CI, evaluation and real AI verification remain open. Run the image with its default entrypoint, set pre-deploy to `/usr/local/bin/tomato migrate` and probe `/readyz`. Keep evaluation actors and the assessment signing value confined to an isolated environment.

### Walkthrough

* **What prevents two assignments?** Ordinary dispatch locks the order then the rider. PostgreSQL limits an order to one open hold and one acceptance across its history. Each physical rider slot can hold only one open reservation or assignment. Retried queue messages must still satisfy these checks.
* **What happens to late acceptance?** PostgreSQL time is sampled after locking. At or after the 30-second deadline a new acceptance returns 409 even before cleanup. Expiry releases the slot and schedules another attempt in the same transaction.
* **How do location writes scale?** A single Redis script updates the current GEO position and last-seen score per rider. There is no location-history write in PostgreSQL. Tracking batches reads, and cleanup limits the work per sweep.

## Run locally with Docker

Use Docker Desktop in Linux container mode or Docker Engine with Compose v2 or newer. Run commands from the repository root. The stack builds Go 1.27.5 and runs PostgreSQL 17.6 and Redis 7.4.5. No local Go installation is required for Compose.

Create `.env` **once**. The following PowerShell block fills the passwords and signing secrets in [.env.example](.env.example) with independent random values. Keep the file private. **Upgrading P0** requires adding a fresh `JWT_SECRET` to the existing private file. **Upgrading P1** requires an independent `PAYMENT_WEBHOOK_SECRET` for HTTP and integration tests. Keep the existing database and Redis passwords.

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

On Linux or macOS with OpenSSL, use this equivalent command.

```sh
(set -eC; umask 077; printf 'POSTGRES_PASSWORD=%s\nREDIS_PASSWORD=%s\nJWT_SECRET=%s\nPAYMENT_WEBHOOK_SECRET=%s\nHTTP_PORT=8080\n' "$(openssl rand -hex 24)" "$(openssl rand -hex 24)" "$(openssl rand -hex 32)" "$(openssl rand -hex 32)" > .env)
```

Start the whole stack with one command.

```sh
docker compose up --build -d --wait
```

Compose requires both passwords and uses them to construct connection URLs. Use hex values to avoid URL escaping. Only the HTTP port is published, on loopback. Change `HTTP_PORT` in `.env` if 8080 is taken. PostgreSQL and Redis have separate persistent volumes. Redis uses AOF and no eviction. The one-shot `migrate` container should exit with code 0 before the app starts.

Open [Swagger UI](http://127.0.0.1:8080/docs) on the running app. Expand an operation, choose **Try it out**, edit the fields and select **Execute**. The page uses the current origin. **Authorize** takes a raw JWT. Log out there to change tokens. Reload to clear the page. Treat actor responses as credentials.

For an isolated assessment, follow **Order walkthrough** in `/docs`. Generate actors and use the role buttons to authorize the first actor of each type. Replace sample IDs and use a new payment event ID per order. On HTTPS or loopback, `auto` in X-Signature signs the outgoing bytes with the brief's public mock value. The server still verifies the webhook. **Rider movement** sends at most 60 updates, five seconds apart. Stop it after delivery. Both helpers require evaluation mode.

**Live tracking** accepts the owner's JWT or current authorization. Executing the tracking operation also opens this panel. Swagger displays the first frame. The panel shows live events and keeps the latest 80. Disconnect and reconnect with Last-Event-ID for order replay and a fresh position. Running tools keep their starting token when you switch roles. A support response can use the local fallback even on HTTP 200.

Check the stack with these commands. In Windows PowerShell use `curl.exe` for curl.

```sh
docker compose ps -a
curl -fsS http://127.0.0.1:8080/livez
curl -fsS http://127.0.0.1:8080/readyz
curl -fsS http://127.0.0.1:8080/openapi.json
docker compose logs app migrate
```

| GET path | Expected result |
|---|---|
| `/livez` | 200 with `{"status":"ok"}` while the process and dispatch loops are live |
| `/readyz` | 200 with `{"status":"ready"}` when the migration ledger matches, Redis answers PING and dispatch heartbeats are current. Returns 503 on dependency failure or drain |
| `/docs` | Interactive HTML served from the binary |
| `/openapi.json` | [OpenAPI 3 specification](internal/httpapi/openapi.json) for implemented routes |

Stop with `docker compose down` to retain data. SIGTERM or Ctrl+C disables readiness, allows up to ten seconds for HTTP requests to finish and closes both clients. If startup fails, check `docker compose config --quiet`, container health and the migration logs. Avoid sharing expanded Compose configuration because it includes credentials.

## Evaluation and operator access

Only on an isolated evaluation deployment, set `EVAL_ENABLED=true` and inject the [specified public mock value](docs/API_DESIGN.md#post-apipaymentswebhook) as `PAYMENT_WEBHOOK_SECRET` and recreate the app with `docker compose up -d --wait`. The default is false. When disabled, the route returns 404 and is absent from the served OpenAPI paths. When enabled, it requires no credentials. Keep responses private. This PowerShell example holds the result in memory.

```powershell
$body = '{"riders":1,"restaurants":1,"customers":1,"near":{"lat":12.97,"lng":77.59},"rider_capacity":2}'
$actors = Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8080/api/eval/actors -ContentType application/json -Body $body
```

The result has the following shape. Ellipses stand for generated UUIDs and one-hour bearer tokens.

```json
{"riders":[{"id":"...","token":"...","capacity":2}],"restaurants":[{"id":"...","token":"..."}],"customers":[{"id":"...","token":"..."}]}
```

Supply all five fields, with nonnegative integer counts, positive integer capacity and finite coordinates within ±85.05112878 latitude and ±180 longitude. Zero counts return empty arrays. Each rider gets exactly the requested slots and an initial Redis GEO position and heartbeat. A failed seed returns 503 and leaves the entire batch disabled. A retry creates a new batch. See [API errors and limits](docs/API_DESIGN.md).

Only a trusted operator with access to the application environment should run the admin CLI. Capture stdout directly in a private shell or secret manager. Avoid terminal transcripts, shell tracing, CI logs and command-line token arguments.

```powershell
$adminToken = docker compose exec -T app tomato admin-token new
```

To reissue, replace `new` with the existing enabled admin UUID (the JWT subject). The CLI never promotes another role. Native Go uses `go run ./cmd/tomato admin-token new` with the same output handling. Use `Authorization: Bearer <JWT>` over TLS on protected routes as they are introduced. Disable an actor or increment its `token_version` in PostgreSQL to revoke outstanding tokens. No public registration, admin or login route exists.

## Orders and payments

Use the [request and response examples](docs/API_DESIGN.md#routes) or `/docs`. Send JSON with `Content-Type: application/json`.

1. As customer, POST `/api/orders` with one opaque `Idempotency-Key` (1 to 128 bytes), restaurant UUID, quoted integer total in minor units and dropoff. An equivalent retry returns the original PLACED response with 201. Changed input returns 409. GET `/api/orders/:id` reads the current state.
2. Sign the exact bytes of the [mock payment](docs/API_DESIGN.md#post-apipaymentswebhook) with HMAC-SHA256 over the decimal Unix timestamp, a dot and those bytes. POST to `/api/payments/webhook` with `X-Signature: t=<seconds>,v1=<hex>`. Skew beyond 300 seconds or invalid authentication returns 401. Replayed events, repeated settlement or an amount mismatch return 409.
3. The restaurant can POST `/api/orders/:id/status` with `{"status":"ACCEPTED"}` after payment, then `{"status":"READY"}`. READY commits MATCH work in PostgreSQL. The background relay and worker handle publication and matching. Pickup and delivery require an assigned rider.
4. For cancellation send `{"status":"CANCELLED","reason":"customer request"}`. Owners may cancel PLACED, the restaurant through ACCEPTED and an admin through READY. Paid cancellations require manual review.

## Rider location

Send `POST /api/riders/:id/location` every five seconds using that rider's bearer token and `Content-Type: application/json`. Success is 204 with an empty body.

```json
{"lat":12.97,"lng":77.59}
```

Both numbers are required. Latitude must be within ±85.05112878 and longitude within ±180. Redis receipt order wins, even for a delayed sample. The API accepts no client timestamp or sequence. Only a valid ping refreshes the heartbeat. If Redis fails, the endpoint returns 503. Send a fresh position on recovery.

The same script seeds evaluation riders and updates `city:geo` and `city:seen`. A rider is offline at age 60 seconds, even before the five-second cleanup loop removes the entry. Location writes never update PostgreSQL. JWT verification reads the actor record. Internal candidate search checks enabled identities, available physical slots and prior attempts against PostgreSQL. It makes no reservations. See [presence and search](docs/DISPATCH_DESIGN.md#rider-presence-and-candidate-order).

Structured request logs include route, status and duration. The application logs cumulative presence counters every five seconds, including pings, invalid updates, missing and offline observations, cleanup removals, Redis calls, errors and microseconds, and search count and microseconds. Use successive differences for rates and mean latency. Logs omit coordinates and credentials.

## Rider offers and dispatch

Run the usual Compose stack. Every server runs the relay and consumers. Apply [migration 003](internal/platform/migrations/003_dispatch.sql) before starting the new binary. Existing Compose configuration starts the migration job automatically. Keep the five-second pings running while polling.

1. With the same rider's bearer token, GET `/api/riders/:id/offers`. Polling returns 200 and `{"offers":[]}` when empty. Live offers are ordered by deadline then offer UUID.
2. POST `/api/riders/:id/offers/:offerId/accept` with an empty body. The database must record acceptance strictly before expiry, 30 seconds after issuance. Success returns the order with status READY. While ASSIGNED, a retry returns the current order without adding another event.
3. As that rider, POST `{"status":"PICKED_UP"}` and then `{"status":"DELIVERED"}` to `/api/orders/:id/status`. Delivery releases the slot. Once the reservation closes, acceptance returns 409.

Example polling response

```json
{"offers":[{"offer_id":"00000000-0000-4000-8000-000000000004","order_id":"00000000-0000-4000-8000-000000000002"}]}
```

PostgreSQL owns capacity, deadlines and work recovery. Redis carries at-least-once notifications. A PENDING offer holds a physical slot even when the client stops polling. Offline riders cannot accept new work. An already assigned order stays assigned if its rider goes offline. See the [dispatch protocol](docs/DISPATCH_DESIGN.md).

### Dispatch operations

Watch JSON logs for `dispatch totals`, `dispatch decision`, `offer accepted`, `offer expired` and quarantine errors. Totals include queue lag, pending messages, oldest overdue work, orders waiting for supply, retries, conflicts and recoveries. Counters are per process. SQL and stream gauges are shared across replicas.

After five deterministic payload failures a work item enters quarantine. Investigate the event ID and correct the publisher or configuration before replay. A trusted operator can run `docker compose exec -T app tomato replay-match <outbox-uuid>`. The command only replaces the current quarantined generation of an eligible paid READY order. Invalid stream entries without a usable UUID are recorded separately without payloads. Never clear the stream or reset a shared database to recover work.

## Track an order

Set `ORDER_ID` to the order UUID and `CUSTOMER_TOKEN` to its owner's JWT in the current shell. These examples use the default loopback port. Use TLS outside local testing. In a browser, use streaming fetch with the Authorization header and an AbortController.

```sh
curl -fsSN -H "Authorization: Bearer $CUSTOMER_TOKEN" "http://127.0.0.1:8080/api/orders/$ORDER_ID/track"
# Reconnect after receiving version 3
curl -fsSN -H "Authorization: Bearer $CUSTOMER_TOKEN" -H "Last-Event-ID: 3" "http://127.0.0.1:8080/api/orders/$ORDER_ID/track"
```

Keep the last complete durable ID per order. Apply replayed order events, replace the view on snapshot, and replace the position and ETA on location frames. A heartbeat comment arrives every 15 seconds. Reconnect with backoff after interruptions and refresh expired credentials. Stop on delivery or cancellation. Arrival estimates use straight-line distances, a 1.3 detour factor and a two-minute pickup allowance. They do not account for traffic or guarantee arrival. See the [wire format](docs/API_DESIGN.md#tracking-and-support) and [NGINX location block](docs/nginx-tracking.conf) for TLS ingress. Direct Compose access needs no proxy.

## Ask about an order

Use the same customer token and order ID as for tracking. The following PowerShell example assumes the environment variables are set in the current session.

```powershell
$headers = @{ Authorization = "Bearer $env:CUSTOMER_TOKEN" }
foreach ($question in 'Where is my order?', 'Why is it late?') {
    $body = @{ order_id = $env:ORDER_ID; question = $question } | ConvertTo-Json -Compress
    Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8080/api/support/ask -Headers $headers -ContentType application/json -Body $body
}
```

The default local fallback recognizes progress, pickup, rider, arrival and delay questions. It reads the same data as the configured model's tools. Unknown intent produces a clarification. The response distinguishes unknown causes from observed waits. See [delay codes and thresholds](docs/ARCHITECTURE.md#ai-support-and-operations).

To enable a provider, configure the five LLM variables below and recreate the app. Use a trusted HTTPS Chat Completions endpoint that supports required function calls and multiple calls per turn. Only enter order questions. The question may be sent to that provider. Keep personal details, addresses and secrets out of the text. Never paste credentials into requests or commit private configuration.

Verify with the two questions above on synthetic orders. Inspect the app's `support totals` logs on an isolated instance. Two successful provider plans should increase `plans` by two and `tools` by three with no increase in `fallback` or `provider_failures`. A successful HTTP response alone can come from local fallback. Tracking and support counters are per process. Durations and latencies are cumulative milliseconds.

## Workload verification

Use the [simulator guide](docs/SIMULATOR.md) for the two required profiles, synchronized burst, contention and fault runs. On Windows with Go and Docker on PATH, run each command from the repository root. Each command builds a local image before the timed run, provisions fresh stores and writes a JSON report under bin/results.

```powershell
powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile A -Seed 42
powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile B -Seed 42
```

## Rate limits

The limiter is enabled by default. Authenticated budgets use the verified actor, method and route template. Connecting an SSE stream costs one request. Each replica also reserves at most 4096 concurrent stream slots including handshakes. Additional connections get 503 until capacity returns. Public actor creation and payment use separate direct-peer IP budgets. Authentication failures use an anonymous bucket. Untrusted forwarding headers are ignored. A shared ingress may therefore share an IP budget. Scope trusted proxies explicitly before a public rollout.

Set RATE_LIMIT_ENABLED=false to disable the limiter. Each budget is a pair of positive integers, refill units followed by burst size, separated by a comma.

| Variable | Default | Scope |
|---|---|---|
| RATE_STANDARD | 10,30 | Per second for ordinary authenticated requests |
| RATE_KITCHEN | 50,600 | Per second for restaurant status changes, allowing two transitions per order in a 300-order burst |
| RATE_ANONYMOUS | 10,30 | Per second for rejected credentials or roles |
| RATE_WEBHOOK | 100,500 | Per second for webhook traffic |
| RATE_SUPPORT | 10,5 | Per minute for support |
| RATE_EVAL | 10,5 | Per minute for actor creation |

A 429 response uses the standard error envelope and Retry-After in whole seconds. A Redis outage returns 503 for support and fixture creation. Other requests use a bounded per-process limiter while Redis is unavailable. Global enforcement resumes when Redis recovers. The local fallback cannot provide a single fleet-wide budget.

## Run with local Go

Install Go 1.27.5 and provide reachable PostgreSQL and Redis instances. Compose keeps its stores private. For a native server use separate local instances and export these variables in your shell or inject them through a secret manager. The executable reads the environment directly. Compose alone reads `.env`.

| Variable | Use |
|---|---|
| `DATABASE_URL` | Required by all commands. PostgreSQL URL including host and database. The migration role needs schema creation privileges in the target schema |
| `REDIS_URL` | Required by the HTTP server. Use a `redis://` or `rediss://` URL |
| `PAYMENT_WEBHOOK_SECRET` | Independent, required by the HTTP server and integration suite. Use a random local value outside isolated assessment runs |
| `JWT_SECRET` | Server and admin CLI require an independent random secret of at least 32 bytes |
| `JWT_ISSUER`, `JWT_AUDIENCE` | Required by native server and admin CLI. Compose defaults to `tomato` and `tomato-api` |
| `EVAL_ENABLED` | Only literal `true` enables fixtures. Empty or `false` disables them |
| `EVAL_MAX_ACTORS`, `EVAL_MAX_SLOTS` | Positive per-request limits, default 1000 actors combined and 5000 total rider slots |
| `LLM_PROVIDER` | `disabled` by default or `chat-completions` |
| `LLM_ENDPOINT` | Full trusted HTTPS URL including the completion path. Required for the enabled adapter. No embedded credentials, query or fragment |
| `LLM_MODEL`, `LLM_API_KEY` | Provider model ID and private bearer key. Missing values select fallback |
| `LLM_TIMEOUT` | Go duration, default `2500ms`, positive and at most `3s`. The server reserves 300 ms for local reads within the three-second support budget |
| `ETA_SPEED_KMH` | Average travel speed from 1 to 200 km/h, default 20 |
| `DISPATCH_RADIUS_KM` | Positive finite search radius in kilometres, default 5 |
| `PORT` | Optional server port, 1–65535, default 8080 |

```sh
go mod download
go run ./cmd/tomato migrate
go run ./cmd/tomato
```

The [migration directory](internal/platform/migrations/) contains embedded SQL files in lexical order. Add zero-padded, sequential files and keep applied files immutable. The runner takes a transaction-scoped advisory lock, checks the applied prefix and commits SQL and ledger updates together. P1 appends `002_business.sql` after the P0 baseline. P4 appends `003_dispatch.sql`. P8 appends `004_routes.sql` for all configurations. Re-run it in Compose with `docker compose run --rm --no-deps migrate` while PostgreSQL is healthy.

## Verification

Run these checks with Go on PATH. The race detector requires a supported host with CGO and a C compiler.

```sh
gofmt -l cmd internal
go mod tidy -diff
go vet ./...
go build ./...
go test ./...
go test -race ./...
docker compose config --quiet
```

Run integration tests in a fresh, dedicated Compose project. Pick an unused project name for each run. The final command removes **only that disposable project's volumes**. Never use it on a shared stack.

```sh
docker compose -p tomato-test run --rm --build integration
docker compose -p tomato-test down -v
```

The integration container runs `go test -tags=integration -count=1 ./...` against real stores. Tests create and drop isolated PostgreSQL schemas and use unique Redis key prefixes for seed and failure checks. The [Linux workflow](.github/workflows/ci.yml) also exercises dependency loss, recovery and shutdown.

The tagged suite includes a 15-second location workload with 100 moving riders. Use `go test -tags=integration -count=1 -v -run TestLOC2IngestionLoad ./internal/httpapi` with isolated store URLs and the test webhook secret to see latency percentiles. See [local verification](docs/VERIFICATION.md).

To exercise the opt-in P4 profiles with disposable stores and the same environment as the integration suite, run `go test -tags=integration,dispatchload -timeout 8m -count=1 -v -run TestDispatchLoad ./internal/httpapi`. In PowerShell quote the complete `'-tags=integration,dispatchload'` argument. See [profile scope](docs/TESTING_STRATEGY.md#simulator-and-concurrency-evidence).

## Optional dispatch policies

Leave BATCHING_ENABLED and SURGE_ENABLED false for ordinary dispatch. Apply migrations first. Set either variable to true in the private application environment and recreate every app replica to exercise it. Use identical flags and ETA_SPEED_KMH values across replicas. Disable flags to stop new policy decisions while keeping the migration and finishing outstanding proposals. Neither flag changes prices, order states or the evaluation hooks.

Batching allows a second compatible unpicked order from the same restaurant. It caps the planned route at two drops and five minutes of modeled additional travel. The second customer's estimated arrival includes the first leg without disclosing the other destination. The existing offer and order endpoints remain independent. Surge prioritizes older due work after sustained local pressure and can extend exhausted searches to 8 km. See the [local verification and review](docs/VERIFICATION.md), [routing rules](docs/DISPATCH_DESIGN.md#p8-policy-details), [policy matrix](docs/SIMULATOR.md#routing-matrix) and [local measurements](docs/PERFORMANCE.md).

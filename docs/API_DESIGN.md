# HTTP and event contracts

[REQUIREMENTS.md](../REQUIREMENTS.md) controls methods, paths, required fields, signatures and evaluation settings. Gin route parameters below become {id} and {offerId} in OpenAPI. The remaining schemas, codes and policies are project choices. Serve interactive OpenAPI at GET /docs with a machine-readable GET /openapi.json. Check examples and route parity in CI.

## P0 infrastructure

Public GET /livez returns 200 with `{"status":"ok"}`. GET /readyz checks PostgreSQL migration history and Redis PING within two seconds. It returns 200 with `{"status":"ready"}` or 503 with the common error shape and code `not_ready`. Both health routes include dispatch loop heartbeats. A stalled loop returns 503 with `not_live` on liveness and `not_ready` on readiness. Responses include a server-generated X-Request-ID. [OpenAPI](../internal/httpapi/openapi.json) describes routes as they become available.

## Identity, errors and access

The [operator CLI](../README.md#evaluation-and-operator-access) supports `admin-token new` for a new dedicated admin and `admin-token <admin-uuid>` for reissue. It writes one credential to stdout after commit. Diagnostics go to stderr. The issuer uses `typ=JWT`, a single audience, a fresh JWT ID, and actor versions starting at 1. The server loads the signing configuration even when evaluation is disabled. The migration command needs only PostgreSQL.

Use Authorization: Bearer <JWT> over TLS. Choose HS256 with an independent random secret of at least 32 bytes in this single trusted application. Pin the algorithm, issuer, audience and token type. Validate signature, exp, iat, nbf if present, subject UUID, role and token_version against enabled actor records. Use a maintained library and [JWT best practices](https://www.rfc-editor.org/rfc/rfc8725.html). Short-lived tokens (default one hour) are issued by the fixture endpoint or a trusted operator CLI for provisioned actors including admins. The brief specifies no login or refresh endpoint. Do not expose arbitrary role registration. Close streams when authorization lapses. Never put tokens in URLs.

Scopes are checked in services and constrained SQL, including nested IDs. Missing or invalid credentials yield 401. Wrong role yields 403. Hide missing and foreign objects behind 404. Reject malformed input with 400, excessive bodies with 413, unsupported media with 415, conflicts with 409, throttling with 429 and dependency failures with 503. Use one JSON error shape for all pre-stream failures:

```json
{"error":{"code":"illegal_transition","message":"Transition is not allowed","request_id":"..."}}
```

Require a single JSON object for nonempty commands, bounded strings, finite coordinates and positive integer minor-unit amounts. Reject ambiguous duplicate fields and trailing JSON. Default body bound 64 KiB. Path IDs are UUIDs. Use UTC RFC 3339 times except webhook Unix seconds. Do not leak internals. No success envelope around evaluation responses.

## Request budgets

All API operations can return 429 with an integer Retry-After header in seconds. Requests consume one token per connection or command, including the tracking handshake. The standard error code is rate_limited. Health and documentation remain outside the API budgets. See [configuration and outage behavior](../README.md#rate-limits).

## Interactive reference

The binary embeds Swagger UI 5.36.0 (the two distribution assets and notices in `internal/httpapi/ui/vendor`). GET `/docs?asset=…` serves an allowlist on the documentation route. The page loads the same deployment's `/openapi.json`. The browser sends JWTs in headers and keeps them in page memory. The server omits the assessment script and simulator controls when the fixture route is off. Only the evaluation editor understands `auto`. It signs the serialized webhook in Web Crypto with the public fixture before sending the actual signature. No runtime key enters the page.

The tracking operation hands its single fetch to a bounded streaming reader. The operation shows the first frame and the panel shows subsequent frames. Disconnect or page exit aborts the fetch. The cursor advances on durable IDs only. The simulation stops on an error, manual stop, page exit or 60 pings. Neither tool starts on page load.

## Routes

| Method and path | Caller and behavior | Success |
|---|---|---|
| POST /api/orders | Customer, required Idempotency-Key header, body below | 201 Order, replay original 201 for same customer/key/body, 409 on reuse with different body |
| POST /api/orders/:id/status | Authorized transition below | 200 Order |
| GET /api/orders/:id | Owning customer, owning restaurant, currently assigned rider or admin | 200 Order |
| POST /api/riders/:id/location | Same rider only, body {"lat":12.97,"lng":77.59} every 5s | 204 |
| GET /api/riders/:id/offers | Same rider only, unexpired pending offers | 200 exact object below |
| POST /api/riders/:id/offers/:offerId/accept | Same rider and matching offer, empty body | 200 Order or 409 for expired, closed or ineligible offer |
| GET /api/orders/:id/track | Owning customer only, authenticated SSE | 200 text/event-stream |
| POST /api/payments/webhook | Signed mock provider only, no JWT | 200 {"received":true} on first valid success |
| POST /api/support/ask | Owning customer only | 200 grounded result below |
| POST /api/eval/actors | Flag-gated fixture creation without additional credentials in isolated evaluation | 200 exact object below |
| GET /docs | Public API reference | 200 HTML |

Order always includes id, status and total. Creation body and minimal result:

```json
{"restaurant_id":"...","total":100,"dropoff":{"lat":12.98,"lng":77.60}}
```
```json
{"id":"...","status":"PLACED","total":100}
```

Use customer from JWT and pickup from restaurant. Accept a quoted total because the mock has no catalog. Real checkout would require server pricing. One currency, no floating-point money. Treat Idempotency-Key as opaque, nonblank and bounded to 128 bytes. [Storage](DATABASE_DESIGN.md) defines atomic replay. Use GET for current state.

Status body is {"status":"ACCEPTED"} or {"status":"CANCELLED","reason":"customer request"}. Require a nonblank cancellation reason up to 256 characters. Policy:

| Source | Target | Allowed actor and guard |
|---|---|---|
| PLACED | ACCEPTED | Owning restaurant, verified payment exists |
| ACCEPTED | READY | Owning restaurant, enqueue durably in same commit |
| READY | PICKED_UP | Assigned rider only |
| PICKED_UP | DELIVERED | Assigned rider only |
| PLACED | CANCELLED | Owning customer, owning restaurant or admin |
| ACCEPTED | CANCELLED | Owning restaurant or admin |
| READY | CANCELLED | Admin only |

All other status requests, including repeated transitions, fail. Terminal states are immutable. Accepting a rider offer does not set the restaurant status ACCEPTED. A retry of the same successful rider acceptance while ASSIGNED returns current Order without repeating effects.

The rider location command accepts exactly numeric `lat` and `lng` within the [GEO range](DATABASE_DESIGN.md). Only the authenticated rider may update the path ID. A successful 204 has no response body. Server receipt order determines freshness. Unknown fields including client timing metadata return 400. Redis unavailability returns 503.

## Exact evaluation shapes

Examples instantiate variable counts and coordinates. Ellipses stand for actual identifiers or tokens. Preserve snake_case, numeric types, array names and nesting exactly.

### POST /api/eval/actors

All fields are required. Send `Content-Type: application/json`. Reject unknown fields, nulls, fractional counts and coordinates outside the [GEO range](DATABASE_DESIGN.md). The default per-request budgets are 1000 total actors (`EVAL_MAX_ACTORS`) and 5000 slots (`EVAL_MAX_SLOTS`). Responses use `Cache-Control: no-store`.

```json
{"riders":1,"restaurants":1,"customers":1,"near":{"lat":12.97,"lng":77.59},"rider_capacity":2}
```
```json
{"riders":[{"id":"...","token":"...","capacity":2}],"restaurants":[{"id":"...","token":"..."}],"customers":[{"id":"...","token":"..."}]}
```

Set EVAL_ENABLED=true on the evaluation deployment. Default false elsewhere and omit the route when disabled. Flag name is our choice. Accept nonnegative counts and positive rider_capacity. Bound total actors and allocated slots by configurable fixture budgets sized above both test profiles. Create requested actors, capacities and tokens atomically in PostgreSQL, placing restaurants at near. Seed riders near that point via the regular ping path before returning success. Use empty arrays for zero counts. On Redis failure return 503 and clean up or disable failed fixtures. This endpoint is privileged by deployment isolation. Do not use production data or credentials.

### GET /api/riders/:id/offers

```json
{"offers":[{"offer_id":"...","order_id":"..."}]}
```

Return {"offers":[]} when empty. Sort by deadline then ID. No pagination wrapper, metadata or expired offers. Supply the same rider's JWT. Polling does not extend deadlines or reserve a second slot.

### POST /api/riders/:id/offers/:offerId/accept

Send an empty body. The current rider must own the offer. Unknown or foreign offers return 404. An offline rider or a closed or expired offer yields 409. A failed dependency yields 503. The first success keeps READY and returns 200 Order. Repeating while ASSIGNED returns the current order, including after pickup. See [acceptance](DISPATCH_DESIGN.md#acceptance-expiry-and-release).

### POST /api/payments/webhook

```json
{"id":"...","type":"payment.succeeded","data":{"order_id":"...","amount":100}}
```

```text
X-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256(secret, "<t>.<raw body>")>
```

Set PAYMENT_WEBHOOK_SECRET on the assessment deployment to the brief's public test value `whsec_aiopen_r2_test`. The variable name is our choice. Inject through the environment, with no code default. Never reuse this publicly known value for real payments.

```mermaid
sequenceDiagram
    participant P as Mock provider
    participant H as Gin webhook
    participant D as PostgreSQL
    P->>H: Raw bytes and X-Signature
    H->>H: Check timestamp and constant-time MAC
    alt Invalid or stale
        H-->>P: 401
    else Authenticated
        H->>D: Lock order and validate amount
        alt Duplicate event or already paid
            H->>D: Roll back
            H-->>P: 409
        else Valid first success
            H->>D: Commit payment and order event
            H-->>P: 200
        end
    end
```

Read bounded raw bytes before binding JSON. Require a single unambiguous timestamp and 32-byte decoded v1 digest. Reject malformed or more than 300 seconds past or future (chosen skew allowance). Compute HMAC over the exact timestamp text, one ASCII dot and unmodified bytes. Compare using constant-time library equality. Then parse the specified type, nonblank event ID (up to 256 characters), order and amount. Use `Content-Type: application/json` for all JSON requests. Unknown order returns 404, mismatched amount 409, unsupported event 400. Persist unique event and order keys even after the timestamp window. A valid replay receives 409 with no duplicate effect, including a newly signed replay. This favors explicit rejection in the rubric over silent success. Sync host clocks. Payment never advances kitchen status automatically.

## Tracking and support

Use fetch streaming with Authorization for browser clients. On reconnect send Last-Event-ID with the last durable order version. Set Cache-Control: no-store. An illustrative frame follows, terminated by a blank line.

```text
id: 5
event: snapshot
data: {"id":"...","status":"READY","total":100,"rider":{"lat":12.97,"lng":77.59,"observed_at":"2026-01-01T12:00:00Z","fresh":true},"eta":"2026-01-01T12:09:00Z","kind":"ASSIGNED","assigned":true,"eta_reason":"ESTIMATED"}

```

Use order events for durable changes and location events for fresh samples or offline changes. Snapshot and order frames carry version IDs. Location frames carry rider, eta and optional eta_reason, without changing the cursor. On post-header errors close and reconnect. See [tracking semantics](ARCHITECTURE.md).

A new connection starts with snapshot. A valid positive cursor replays order frames strictly after it through the current version, then sends snapshot at that same watermark. Invalid, unavailable or future cursors reset to snapshot. Historical order frames contain id, status, total and kind only. Live order frames also include snapshot fields. Never replay coordinates. Every 15 seconds a comment keeps the stream open. The server closes after a terminal frame, revocation or expiry.

On a fresh ping the UTC eta is ESTIMATED. With UNASSIGNED, RIDER_OFFLINE, UNAVAILABLE (location dependency failure) or CANCELLED, rider and eta are null. DELIVERED uses the actual timestamp with null rider. An offline rider remains assigned. Retry on disconnect using the last fully processed ID and the same order. No sticky session is required.

POST /api/support/ask request and example response:

```json
{"order_id":"...","question":"Why is it late?"}
```
```json
{"order_id":"...","status":"READY","answer":"Your order is ready. No eligible rider was found on the last search.","delay_reason":"NO_RIDER","eta":null}
```

Also handle "Where is my order?", pickup, assignment and arrival questions. Require an owning customer bearer token and an order UUID. Accept a nonblank question up to 1,000 Unicode characters. Return only order_id, status, answer, delay_reason and eta with Cache-Control set to no-store. Unsupported intent returns a clarification with null status, delay_reason and eta. Progress questions and terminal orders have null delay_reason. A nonterminal delay question with insufficient evidence returns UNKNOWN. Arrival follows tracking semantics, including actual delivery time. A location dependency error leaves eta null and the answer explains uncertainty.

The response schema is shared by configured provider plans and deterministic fallback. Their counts are separate in metrics. The common errors include 400 for invalid commands, 401 for invalid authentication, 403 for a different role, 404 for an unknown or foreign order and 503 for unavailable order data. See [configuration and examples](../README.md#ask-about-an-order).

The per-process SSE admission ceiling is 4096 including handshakes. A full hub returns the existing 503 envelope before streaming. Disconnect and failed initial reads release their slots.

Optional routing adds no request or response fields. A paired offer whose original assignment was picked up or cancelled can return the existing unavailable-offer 409. The rider should poll again. The ETA may include a preceding stop. No additional order identifier, destination or route object is returned.

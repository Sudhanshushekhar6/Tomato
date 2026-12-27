# Requirements and evidence map

[Brief](../REQUIREMENTS.md) → [implementation phases](IMPLEMENTATION_PLAN.md) → [automated test definitions](TESTING_STRATEGY.md). P0 covers infrastructure only. Points are the brief's weights, not a predicted result.

## Scored criteria

| Criterion | Points | Deliverable and phase | Automated evidence |
|---|---:|---|---|
| API design and auth | 10 | P0–P1, P6 and P9. Gin routes, JWT roles, object checks, validation, common errors and /docs | API1, AUTH1, ENG1, ENG3 |
| State machine and idempotency | 15 | P2 and P4. Locked transitions, cancellation, payment gate and customer-key replay | ORD1, ORD2, PAY2, DB1 |
| Location store | 10 | P3. Efficient Redis GEO updates, nearest queries and offline detection | LOC1, LOC2, LOAD1 |
| Dispatch under concurrency | 20 | P2, P4 and P7. Durable MATCH, slot holds, 100 riders, 300 orders in two minutes and zero double assignments | DB1, DSP1–DSP4, REC1–REC3, LOAD1 |
| Realtime tracking and ETA | 15 | P5. Customer SSE, rider movement, status, reconnect and remaining-route estimate | SSE1, SSE2, ETA1, ENG3 |
| Payment webhook | 10 | P2. Raw-byte signature, timestamp, persistent dedupe and rejection of forgery/replay | PAY1, PAY2, ORD2 |
| AI support | 10 | P6. Actual tool reads, safe answer rendering and operational classification | AI1, AI2, AUTH1 |
| Engineering | 10 | P0–P9. CI, tests, migrations, public deployment, README and recovery | ENG1–ENG3, API1, REC1–REC3, SIM1, LOAD1 |
| Any working live bonus | +30 | P7 and P9 rate limiting first. P8 optional batching and surge | RATE1, ENG3, BAT1, SUR1 as enabled |

Maximum base 100. Maximum including bonus 130. The brief gives no per-feature split. Confirm at least one enabled feature through the deployed API.

## Functional coverage

| Brief item | Design and task | Tests |
|---|---|---|
| Architecture and scope | [Architecture](ARCHITECTURE.md), P0/P4/P5. One deployable, queue worker outside HTTP, five-second pings, SSE. Backend only. 50,000 orders/day planning context | ENG1, REC1, LOC2, SSE1, LOAD1 |
| M1 | [Access matrix](API_DESIGN.md), P1. Customer, restaurant, rider, admin, JWT and errors | AUTH1, API1 |
| M2 | [Lifecycle](ARCHITECTURE.md) and [keys](DATABASE_DESIGN.md), P2/P4. All legal edges, cancellation and create replay | ORD1, ORD2, DB1 |
| M3 | [Presence](DISPATCH_DESIGN.md), P3. GEO and age >= 60s means offline | LOC1, LOC2 |
| M4 | [Dispatch protocol](DISPATCH_DESIGN.md), P4. Nearest available within radius, 30s offer, next rider, parallel safety and capacity | DSP1–DSP4, REC1–REC3, LOAD1 |
| M5 | [Tracking](ARCHITECTURE.md), P5. Own-order stream and changing ETA | AUTH1, SSE1, SSE2, ETA1 |
| M6 | [Webhook](API_DESIGN.md), P2. Mock signature and payment before ACCEPTED | PAY1, PAY2, ORD2 |
| M7 | [Support](ARCHITECTURE.md), P6. Both questions, tool-derived status and delay reasons | AI1, AI2 |
| G1 | Race integration suite on real stores, P4 | DSP1–DSP4, PAY2, REC2 |
| G2 | Separate 200-order, 100-moving-rider script profile, P7 | SIM1 |

## API compatibility gates

P1 evidence includes [DB1 migration and constraint tests](../internal/platform/business_integration_test.go), [AUTH1 JWT rejection tests](../internal/auth/tokens_test.go), [API1 validation](../internal/httpapi/eval_test.go) and [API1, AUTH1 and LOC1 integration tests](../internal/httpapi/identity_integration_test.go). Protected test handlers exercise the middleware and scoped SQL before the corresponding business routes ship. LOC1 in P1 covers only initial GEO and seen writes.

P2 includes the [lifecycle matrix](../internal/orders/status_test.go), [signature boundaries](../internal/payments/webhook_test.go) and [ORD1, ORD2, PAY1, PAY2 and producer REC1](../internal/httpapi/orders_integration_test.go). P2 delivery fixtures seed reservations in SQL. P4 covers the complete HTTP flow.

P3 includes the [LOC2 millisecond boundary](../internal/riders/heartbeat_test.go) and [LOC1, LOC2 and AUTH1 integration checks](../internal/httpapi/location_integration_test.go), including a 100-rider ping workload. [Verification](VERIFICATION.md) records the scope of local runs.

P4 includes [DSP1–DSP4 transaction tests](../internal/dispatch/dispatch_integration_test.go), [REC1–REC3 recovery tests](../internal/dispatch/recovery_integration_test.go), [HTTP acceptance, delivery and invariant checks](../internal/httpapi/offers_integration_test.go) and [early load profiles](../internal/httpapi/dispatch_load_test.go). The P7 driver now covers real loopback HTTP.

P5 covers [SSE1, SSE2 and AUTH1](../internal/httpapi/tracking_integration_test.go), [ETA1 and slow writes](../internal/tracking/tracking_test.go) and sampled tracking in the dispatch profiles.

P6 covers [AI1, AI2 and ownership](../internal/httpapi/support_integration_test.go), [provider protocol, classification thresholds and validation](../internal/support/model_test.go) and [API1](../internal/httpapi/router_test.go). Configured external provider verification is a separate smoke check.

P7 includes [SIM1 and LOAD1](SIMULATOR.md), [SQL audits](../cmd/simulator/audit.sql), [RATE1](../internal/httpapi/limits_integration_test.go) and the [measurement reports](PERFORMANCE.md).

Use exact [wire examples and deployment settings](API_DESIGN.md). API1 covers every row's route and schema. Additional checks follow.

| Method and path | Phase and additional evidence |
|---|---|
| POST /api/orders | P2 ORD1, Idempotency-Key and required id/status/total |
| POST /api/orders/:id/status | P2/P4 ORD2, PAY2, REC1 |
| GET /api/orders/:id | P2 AUTH1, ORD2, mandatory Order fields |
| POST /api/riders/:id/location | P3 LOC1, LOC2 |
| GET /api/riders/:id/offers | P4 DSP3, exact offers array with offer_id and order_id |
| POST /api/riders/:id/offers/:offerId/accept | P4 DSP1–DSP4, AUTH1 |
| GET /api/orders/:id/track | P5 SSE1, SSE2, ETA1 |
| POST /api/eval/actors | P1/P9 ENG3, environment gate enabled, counts, near, rider_capacity, tokens and capacity |
| POST /api/payments/webhook | P2/P9 PAY1, PAY2, ENG3, exact mock payload, X-Signature and environment-injected test value |
| POST /api/support/ask | P6 AI1, AI2 |
| GET /docs | P0/P9 ENG1, ENG3, API1. Embedded Swagger UI, browser lifecycle, evaluation gating and SSE replay via [browser smoke](../scripts/swagger-smoke.cjs) |
| GET /openapi.json | P0 API1 [route parity and documentation smoke](../internal/httpapi/router_test.go) |
| GET /livez and GET /readyz | P0 ENG1/ENG2 [migration and pool checks](../internal/platform/stores_integration_test.go), [Compose outage and recovery](../.github/workflows/ci.yml) |

## Submission and walkthrough

P9-A covers local release preparation in the [Railway runbook](RAILWAY.md), [configuration reference](RAILWAY_ENV.md) and [local evidence](VERIFICATION.md#p9-a-local-rehearsal). For P9-B use the [PowerShell walkthrough](../scripts/railway-smoke.ps1) on an authorized isolated deployment for API1, PAY1, SSE1, AI1, RATE1 and ENG3. Record external evidence separately. Provider plans, hosted CI, the public URL and the unlock comparison remain open.

P9 requires an eligible public GitHub repository created after brief unlock, an accessible deployed backend and exact evaluation hooks. ENG3 exercises public access, deployment and hooks. Compare trusted repository creation metadata with the actual unlock timestamp. Record this manually if the timestamp cannot be obtained automatically. A local commit date cannot prove eligibility. No publication or push without owner approval.

| Walkthrough question | Explanation and demonstration |
|---|---|
| How is double assignment prevented? | P4 locks order then rider. A unique live hold, a unique historical acceptance and one live occupant per slot survive duplicate delivery. Show DSP1, DSP2 and LOAD1 audits |
| What happens after timeout? | P4 samples database time after locking. A new acceptance at or after expiry fails with 409 even before the sweep. Expiry releases capacity and schedules the next candidate. Show DSP3 |
| How do location writes scale? | P3 uses one atomic Redis script per ping, one latest position and seen score per rider, no SQL location history, bounded cleanup and batched reads. Show LOC2 and LOAD1 measurements |

P8 adds [BAT1 and SUR1](../internal/dispatch/routing_integration_test.go), [modeled detour checks](../internal/dispatch/batch_test.go), an additive [migration](../internal/platform/migrations/004_routes.sql) and [flag comparisons](PERFORMANCE.md). Rate limiting is the default bonus. The brief awards a single live bonus category. Local evidence does not establish deployment credit.

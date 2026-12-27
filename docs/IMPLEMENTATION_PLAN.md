# Implementation plan

This is a sequence of future changes. No code or deployments are implied. Each phase depends on the listed predecessors and inherits their checks. Test IDs refer to the [testing strategy](TESTING_STRATEGY.md). Keep each phase reviewable. Update OpenAPI, examples, migrations, metrics and tests alongside behavior. [Traceability](REQUIREMENTS_TRACEABILITY.md) links the work to scoring.

## P0 · Establish the executable and verification pipeline

- **Depends on** approved design and an available Go and Docker toolchain.
- **Work** Initialize Go module, Gin composition root, typed configuration, structured logging and shutdown. Pin compatible Go, PostgreSQL and Redis versions supporting GEOSEARCH and XAUTOCLAIM. Create Compose with private volumes, migration runner, health endpoints, bounded connection pools, OpenAPI skeleton and multi-stage image. Add GitHub Actions for formatting, vet, tests, race detector, schema checks and image build on Linux. Use minimal workflow permissions and no deployment credentials on pull requests.
- **Accept when** a clean checkout starts with one documented Compose command and supplied local configuration. Empty migration baseline is repeatable. Missing configuration fails safely, /docs loads, readiness reacts to dependency loss and logs contain no secret values.
- **Tests** ENG1, ENG2 baseline, API1 documentation smoke.

## P1 · Establish identity and database constraints

- **Depends on** P0.
- **Work** Add [schema](DATABASE_DESIGN.md) migrations and transaction helpers. Implement actor provisioning, CLI admin issuance, JWT middleware, resource checks, validation, problem mapping and evaluation actor creation with initial pings. Define exact request/response fixtures.
- **Accept when** a fresh database enforces slot and payment constraints. Actor arrays match requested counts, capacities and usable distinct tokens. Flag-off hides the route. A rider cannot act for another.
- **Tests** DB1, API1, AUTH1, LOC1 seed smoke.

## P2 · Make orders and payments durable

- **Depends on** P1.
- **Work** Implement create/get/status, immutable creation replay, state history, cancellation, signature verification, payment uniqueness, and transactional READY outbox insertion. Include reservation-release helper and guard pickup by assignment. Do not expose an incomplete deployment.
- **Accept when** concurrent duplicate commands produce one order, invalid transitions fail, acceptance requires a verified payment and READY commits exactly one current work item even with the queue unavailable. Cancellation/payment races always preserve review evidence.
- **Tests** ORD1, ORD2, PAY1, PAY2, REC1 producer cases, API1.

## P3 · Make presence efficient and observable

- **Depends on** P1. Can precede P2.
- **Work** Complete ping endpoint, atomic GEO and seen updates, ranked search, bounded cleanup and freshness helpers. Instrument Redis latency and missing observations.
- **Accept when** coordinate and identity checks hold, silent riders disappear at the 60-second boundary without relying on cleanup and a new ping restores eligibility.
- **Tests** LOC1, LOC2, AUTH1.

## P4 · Close the dispatch loop

- **Depends on** P2 and P3.
- **Work** Implement leased relay, Streams consumer group, SQL matching, slot reservations, offers API, timed acceptance, sweeper, delayed retries, reconciliation and quarantine. Connect pickup, delivery and cancellation. Instrument end-to-end timings and backlog.
- **Accept when** an order can reach delivery through public routes. Concurrent workers cannot overbook or double assign. Timeout selects a different available candidate. Queued work recovers after worker and Redis failures. No HTTP dispatch fallback exists.
- **Tests** DSP1–DSP4, REC1–REC3, ORD2 full lifecycle, DB1, API1.

## P5 · Deliver live tracking

- **Depends on** P4.
- **Work** Implement batched snapshot reader, customer-scoped SSE, durable version replay, reconnect handling, timeouts, ETA calculation and offline behavior. Configure ingress streaming and document a client example.
- **Accept when** two clients see location and status changes without polling the API. Reconnect retrieves missed durable changes and latest position. Terminal and slow connections release resources.
- **Tests** SSE1, SSE2, ETA1, AUTH1.

## P6 · Ground support in real data

- **Depends on** P5 for shared ETA and P4 for evidence.
- **Work** Add provider-independent adapter, configured provider integration, scoped tools, structured intent validation, templates, delay classifications and fallback metrics.
- **Accept when** both required questions work on real orders. Malicious prompts and provider failures cannot invent a status, disclose another order or alter state. Operations can count delay reasons.
- **Tests** AI1, AI2, AUTH1, API1.

## P7 · Prove performance and add the first bonus

- **Depends on** P4 for simulator, P5 and P6 for end-to-end validation.
- **Work** Build a seeded Go simulator with both workload profiles, automated invariant auditing and a reproducible report. Add rate limiting, scoped budgets, Retry-After and metrics. Tune worker pools, database plans and proxy limits using measurements.
- **Accept when** both profiles finish with zero invariant breaches, evidence of successful assignments and no lost orders. Normal evaluation traffic avoids throttling. A controlled excess burst gets 429 and recovers.
- **Tests** SIM1, LOAD1, RATE1, ENG2, full regression suite.

## P8 · Optional dispatch improvements

- **Depends on** P7. Skip if it threatens core reliability.
- **Work** Implement route migration, two-order batching and surge policy in separate changes behind independent flags. Include cancellation, expiry and ETA effects.
- **Accept when** enabled policies demonstrably change matching or routing in intended fixtures without violating nearest-first ranking, assignment or isolation. Disabled behavior passes baseline regression.
- **Tests** BAT1, SUR1, DSP1–DSP4, ETA1, LOAD1 with each flag combination.

## P9 · Verify release and submission

- **Depends on** P0–P7 and any enabled P8 functionality. Public changes require owner approval.
- **Work** Document setup, configuration, signing, API, failure recovery, simulator, operational dashboards, rollback and walkthrough answers in README. Confirm repository creation time against the actual unlock time. Validate the image on a clean isolated environment. After approval publish to the eligible public repository and deploy with TLS, persistent stores, running workers and evaluation settings. Enable tested bonus behavior.
- **Accept when** CI is green, an external client can exercise every exact hook, SSE flushes through the proxy, both support questions work, the live bonus is observable, and public visibility, repository age and deployment URL are verified. Record revision, run evidence and known limits without secrets.
- **Tests** ENG1–ENG3, API1, PAY1, SSE1, AI1 provider smoke, RATE1 and selected optional bonus smokes. Run full load only on authorized isolated targets.

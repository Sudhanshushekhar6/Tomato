# HTTP simulator

Run only against an isolated deployment. Each run provisions a fresh fleet. Earlier fleets sharing a pickup area can receive offers for later runs. Separate the stores for each repetition. Use fresh credentials and keep the assessment webhook setting in the process environment.

## Reproducible Windows runs

From the repository root, use Go 1.27.5 on PATH, Linux containers and Docker Compose. Start each command in a separate PowerShell process. The [runner](../scripts/benchmark.ps1) generates a unique project, disposable secrets and loopback-only ports, builds before measurement and removes its own test volumes on exit. It reads the mock webhook value from the brief. The default seed is 42. Keep the host awake for the full measurement and drain.

```powershell
powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile A -Seed 42
powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile B -Seed 42
powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile Burst -Seed 42
powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile Contention -Seed 42
powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile Fault -Seed 42
```

The wrapper writes aggregate JSON to bin/results. A uses 200 orders in a ten-second arrival window. B spaces 300 requests 400 ms apart for 120 seconds. Burst releases all jobs together with 16 checkout slots. Contention starts one forced two-way parallel Go rebuild at the start of B. Fault replays creation commands, leaves selected riders silent and lets selected offers expire. The fault profile has a longer drain. Do not include fault or contention runs in the healthy baseline.

## Standalone driver

Set EVAL_ENABLED=true in the isolated application and inject PAYMENT_WEBHOOK_SECRET independently into both processes. The optional SIM_DATABASE_URL should identify a read-only account on that same isolated PostgreSQL database. The simulator enforces read-only transactions on its connection. No SQL writes provision actors or advance orders. With no SQL connection, timing uses HTTP completion, database audits and authoritative event latencies are unavailable, and Audits is zero.

```sh
go build -o bin/simulator ./cmd/simulator
bin/simulator -base http://127.0.0.1:8080 -orders 200 -duration 10s -riders 100 -seed 42 -out a.json
bin/simulator -base http://127.0.0.1:8080 -orders 300 -duration 120s -riders 100 -seed 42 -out b.json
bin/simulator -help
```

The driver accepts HTTPS and loopback HTTP. It refuses URL credentials and redirects. Requests use the exact public actor hook, a unique run prefix for creation and payment IDs, signed raw webhook bytes, restaurant transitions, rider pings, polling and acceptance, pickup and delivery. A negative ownership probe expects a 404. The JSON contains counts and timings only. Never publish fixture responses or raw application logs.

| Option | Default and meaning |
|---|---|
| -seed, -customers, -restaurants | 42, 10, 1. The fixture hook places restaurants at a shared origin |
| -riders, -capacity | 100 movers with two slots each |
| -orders, -duration, -rate | 300 over 120s. A positive rate sets creations per second independently of the measurement window |
| -ping, -poll | Five-second movement and 400 ms offer polling, staggered by rider |
| -tracking, -sample | Up to 30 concurrent streams, one target per ten orders rotating across customers. Zero tracking disables SSE |
| -pickup, -delivery | 150 ms and 400 ms simulated service delays. These are accelerated functional checks |
| -accept, -offline | Acceptance probability 1 per offer, offline probability 0 per rider. Ignored offers are never accepted on a later poll. Seeded silent riders age out at 60s |
| -duplicate, -burst | Optional idempotency replay and synchronized release |
| -timeout, -drain | Five seconds per ordinary request and SSE handshake, up to 60 seconds to drain after cutoff |

Input positions, movement phases, customer selection and per-rider decisions are seeded. UUIDs, task scheduling, actual offers and execution times vary. The driver sends moving GPS samples around the pickup area. It does not emulate street geography.

## Interpret results

Window uses the database clock for created, accepted and delivered counts when auditing succeeds. Final uses completed API calls cross-checked against SQL. Pending includes orders that never completed checkout. The process exits nonzero on API failures, audit errors, incomplete work, inconsistent SSE or invariant violations. Always inspect Errors and Audits before interpreting a zero violation count.

The [audit](../cmd/simulator/audit.sql) checks a consistent snapshot around every three seconds and at drain. It checks historical slot overlap, capacity, late acceptance, actor and state history, payment effects, duplicate assignments, matching slots and current dispatch work. The driver compares accepted riders and final order counts against HTTP observations. A simulation expects the full success lifecycle, so an unexpected cancellation is a failure.

LatencyMS uses nearest-rank p50, p95 and p99 in milliseconds with at most one million samples per operation. API covers ordinary calls including polling. Offer and assignment start at READY. SSE measures durable event age at the client using an initial database clock sample, including transport and poll delay. Config durations in JSON use nanoseconds. ElapsedMS includes drain. Server samples include maximum observed pool occupancy, accumulated pool wait, queue lag, pending messages, heap and goroutine counts, cumulative Redis presence calls and microseconds, and cumulative slow-client drops. The wrapper reads Linux cgroup CPU microseconds and peak bytes when available. Those include server startup. Periodic gauges can miss short spikes. The direct driver does not read Docker logs.

## Routing matrix

The first P8 comparison uses the same driver, seed, fleet and cadence with a two-second simulated pickup in every arm. This lets a rider poll for a second offer before pickup. The comparison baseline also uses two seconds. Keep this matrix separate from P7's faster service times. In an interactive PowerShell session run the following block from the repository root.

```powershell
foreach ($profile in 'A','B','Burst') {
    powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile $profile -Seed 42 -LongPickup
    powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile $profile -Seed 42 -LongPickup -Batching -Surge
    if ($profile -ne 'A') {
        powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile $profile -Seed 42 -LongPickup -Batching
        powershell.exe -NoProfile -File scripts/benchmark.ps1 -Profile $profile -Seed 42 -LongPickup -Surge
    }
}
```

For the revised P8 comparison, repeat the same commands with -PacedPolling in place of -LongPickup. This uses a one-second polling interval and a 2500 ms simulated pickup for every arm. Five-second movement, SSE sampling, arrival pacing, actor counts and seed are unchanged. Keep comparisons within a matrix.

Server.routes counts committed route plans, including closed ones. The audit requires exactly two assignments on the same rider per route, matching releases for each closed route and no accepted proposal missing its partner. Route counts show matching decisions. The driver advances each delivery independently and cannot measure actual road savings. Surge activation is verified separately in the sustained-pressure fixture.

# Tomato Live on Railway

P9-A prepares the release locally. P9-B requires explicit approval to publish and deploy. Run external traffic only on a separately authorized isolated target. See [local evidence](VERIFICATION.md#p9-a-local-rehearsal) and [the submission gates](REQUIREMENTS_TRACEABILITY.md#submission-and-walkthrough).

## Set up the services

1. Confirm the repository was created **after** assessment unlock. Obtain approval for the reviewed revision, publish that revision and require green hosted CI on it. The build needs the root [Dockerfile](../Dockerfile), [.dockerignore](../.dockerignore), go.mod, go.sum, cmd and internal including embedded SQL, HTML, OpenAPI and simulator audit SQL. Include the workflow, Compose, tests, scripts, template, sanitized results, brief and documentation for reproducibility. The README alone cannot build.
2. In Railway create a dedicated project/environment with all three services in one region. Use separate stores, keys, domains and access controls for assessment and production. Provision [PostgreSQL](https://docs.railway.com/databases/postgresql) and [Redis](https://docs.railway.com/databases/redis). The local compatibility baseline is PostgreSQL 17.6 and Redis 7.4.5. Check version compatibility including GEOSEARCH, XAUTOCLAIM, Lua and Streams. Verify volume mounts at the actual PostgreSQL data directory and Redis data directory, usable disk space and restart persistence. Disable public TCP proxies for both. Use [private networking](https://docs.railway.com/networking/private-networking) and authentication, with certificate-verified TLS where configured. Never copy local Compose host names or its plaintext DB options to public connections.
3. Create an empty backend service, stage the settings below and connect the approved GitHub source at repository root. Disable automatic rollout of unreviewed revisions. Use the [Dockerfile builder](https://docs.railway.com/builds/dockerfiles) with default build command and no custom cache mounts. Railway requires service-specific cache IDs. The image uses ordinary layer caching and embeds migrations and API docs. The final Alpine image includes CA roots and runs as 65532:65532. No writable app volume or separate worker service is required. Use dashboard settings because [legacy JSON/TOML configuration](https://docs.railway.com/config-as-code) cannot be adopted by new services.
4. Apply the [sanitized template](../deploy/railway.env.example) following the [complete variable reference](RAILWAY_ENV.md). Change the service names in references if needed. Confirm both resolve to private endpoints, PostgreSQL is writable and the database role has schema DDL for migrations and application DML. Use a dedicated database owner with no cluster administration rights. Restrict service access, store keys privately and [seal](https://docs.railway.com/variables) sensitive literal values after securing recovery copies. Keep secrets out of source, shell history, Actions and build arguments. Use identical runtime settings and keys on all replicas of one environment.
5. Set [Pre-deploy Command](https://docs.railway.com/deployments/pre-deploy-command) to `/usr/local/bin/tomato migrate`. Leave [Start Command](https://docs.railway.com/deployments/start-command) **empty** to run the image entrypoint `/usr/local/bin/tomato` without arguments. Set the [healthcheck](https://docs.railway.com/deployments/healthchecks) path to `/readyz` with a 120s startup allowance. Leave `PORT` unset for Railway to inject. Keep one always-running replica, sleeping/serverless mode off, restart on failure and [draining time](https://docs.railway.com/deployments/deployment-teardown) 20s. HTTP drains for up to 10s on SIGTERM. Worker cancellation, SQL leases and pending-message reclamation cover restart. Migration failure must halt rollout.
6. Once authorized, deploy and verify migration logs, readiness, worker heartbeats and store connections. Generate an HTTPS domain for the **backend only**, routed to the injected port. Preserve raw webhook bytes and authorization headers. Exclude SSE from proxy buffering, caching and transformations. Verify externally before announcing a URL. Railway's [edge limits](https://docs.railway.com/networking/public-networking/specs-and-limits) allow active requests up to 15 minutes, with a five-minute no-data limit. Expect reconnects despite 15s heartbeats. Reconnect using the last complete durable `Last-Event-ID` for that order, refresh expired one-hour tokens, accept a fresh location snapshot and stop after a terminal event.
7. Run the approved external checks below. Record revision, CI run, URL, settings excluding secrets, timestamps, response codes, tool counters, latency and audit summaries. Keep ordinary dispatch and tested rate limits for the live bonus. After assessment disable fixtures, rotate keys, retire synthetic credentials and dispose of test data according to retention policy.

## Migrations and rollback

The [runner](../internal/platform/schema.go) uses the same binary as the server, with the `migrate` argument and only `DATABASE_URL`. No migration utility, mounted repository or Redis is needed. The equivalent native command is `go run ./cmd/tomato migrate`. With local Compose and PostgreSQL already healthy, use `docker compose run --rm --no-deps migrate`. To test the actual image privately with the DSN in the environment and a database routable from Docker, run the following from the repository root.

```powershell
docker build -t tomato:ready .
docker run --rm -e DATABASE_URL tomato:ready migrate
if ($LASTEXITCODE) { throw 'Stop rollout and inspect migration history and access' }
```

The ordered [embedded files](../internal/platform/migrations/) are `001_baseline.sql` (ledger baseline), `002_business.sql` (identity, capacity, orders, payments and events), `003_dispatch.sql` (dispatch and offers) and `004_routes.sql` (route membership, required even with both policies off).

* **Fresh database** Create a dedicated empty database, configure the primary URL and run pre-deploy once. Check `SELECT name, applied_at FROM schema_migrations ORDER BY name;` from an authorized private SQL client. Expect four rows named `migrations/001_baseline.sql` through `migrations/004_routes.sql`. Then start the backend. The server never migrates automatically. `GET /livez` checks the process and dispatch loops. `GET /readyz` also requires an exact ledger, Redis PING and no shutdown. Both return 200 when healthy and 503 when their requirements fail.
* **Upgrade** Take a recoverable backup and test the upgrade on a copy. Check compatibility with the running revision. Plan a maintenance window for ledger changes because the old binary rejects a newer ledger. Serialize releases. Inside one transaction the runner obtains `pg_advisory_xact_lock(hashtext('tomato.migrations'))` before creating the ledger, verifies the exact filename prefix and commits only the missing suffix with its entries. Concurrent migrations wait or time out. Re-execution is safe. There are no file checksums, so leave applied SQL immutable.
* **Failure** A SQL error, incompatible history or 30s migration timeout aborts the transaction and returns nonzero. Railway stops that release. Check private connectivity, DDL rights, blocking locks and history, then retry deliberately. If a connection died at commit, inspect the ledger first. Never manually mark SQL as applied.
* **Recovery** Enable [scheduled volume backups](https://docs.railway.com/volumes/backups), check actual retention and take manual backups before changes. Keep encrypted logical backups using `pg_dump -Fc` and rehearse `pg_restore --exit-on-error` to a new empty database. For the same ledger, roll back to a previously tested compatible image and configuration. For a schema mismatch prefer a forward repair. There are no down migrations. If restoration is unavoidable, stop writes and all workers, preserve the current database, assess any lost transactions and reconcile payments. Restore privately to a separate database with a matching binary, use a clean isolated Redis instance, re-establish rider presence and verify dispatch reconciliation, readiness and invariants before switching traffic. Do not mix old Redis messages with another database timeline.

## Resource starting point

These are proposed limits and volume budgets subject to platform availability. They are estimates for a small assessment deployment, without high availability or a cost guarantee.

| Service | Replicas | CPU | RAM | Persistent space | Initial policy |
|---|---:|---:|---:|---:|---|
| Backend | 1 | 1 vCPU | 512 MiB | none | 3 embedded dispatch consumers, 16 PostgreSQL and 16 Redis connections maximum per app |
| PostgreSQL | 1 | 1 vCPU | 1 GiB | 5 GiB initially | Retain WAL durability, monitor lock waits, I/O and disk. Allow at least 32 app connections during two-process overlap plus migration, monitoring, operator and audit headroom |
| Redis | 1 | 0.5 vCPU | 512 MiB | 1 GiB initially | Dedicated instance, target 256 MiB maxmemory, noeviction, AOF every second with rewrite headroom |

Confirm Redis persistence, policy, memory and write health with the service's private admin tools (`CONFIG GET appendonly appendfsync maxmemory maxmemory-policy` and `INFO persistence`). Apply settings persistently through the chosen service configuration. Preserve authentication and its startup command. Alert early on rejected writes, disk growth, AOF failures or memory saturation. Redis stores ephemeral presence and rate budgets as well as notifications. PostgreSQL remains authoritative. Recovery republishes work, but lost presence needs new pings and lost rate buckets can refill.

The [existing local evidence](PERFORMANCE.md) used Docker Desktop with 12 logical CPUs and 3.93 GB shared. P7 B3/B4 had 299 assignments and 298 deliveries at 120s, 300 completed after drain and 584/592 ms assignment p95. [Revised P8 ordinary dispatch](results/p8r-off-b.json) used slower one-second polling and 2.5s pickup. It recorded 299 assigned and 291 delivered at cutoff, all 300 delivered by 123.421s, 41 clean audits, 1179 ms assignment p95 and 30.71 ms API p95. Backend CPU consumption was about 55.67 CPU-seconds and peak memory 26,247,168 bytes. The last paced checkout starts only 400 ms before cutoff. A full drain does not establish 300 in-window assignments.

Use Railway CPU, memory, restarts, network and disk graphs alongside JSON logs. Probe health continuously outside the deployment check. Alert on sustained 503s, increasing dispatch lag/oldest overdue work, quarantine, publish failures, high pool waits, Redis errors, tracking slow drops and AI fallback spikes. If B misses its target, compare arrival times, regional RTT, poll cadence, 429s and remaining drain first. Keep the exact test unchanged. If CPU throttles, try 2 app vCPUs. If the queue grows with spare database capacity, test a second replica (six consumers, up to 32 connections per store, plus rollout headroom). If SQL waits dominate, inspect locks and I/O, increase DB CPU/RAM first and review the fixed pool in code. For Redis saturation increase memory or CPU and check persistence latency. Avoid overlapping builds. Preserve locking, payment gates, expiry checks and audit coverage.

## Real AI setup

[Tomato's only external adapter](../internal/support/model.go) implements OpenAI-compatible Chat Completions with HTTPS JSON POST, bearer authentication, no redirects and a 64 KiB response cap. A provider must support [function calling](https://developers.openai.com/api/docs/guides/function-calling), required tool selection and multiple calls in one turn. It must return one choice ending in `tool_calls` with unique function IDs and empty JSON object arguments. Other providers require the same protocol. Native Responses, Anthropic Messages and arbitrary text generation are unsupported.

1. With an authorized API project and existing quota, follow the [OpenAI quickstart](https://developers.openai.com/api/docs/quickstart). Select the project on the [API keys page](https://platform.openai.com/api-keys), create a new secret key and restrict access to the needed Chat Completions write operation where supported. Save it directly in the private secret manager. Stop if credit purchase or additional billing is needed.
2. Set `LLM_PROVIDER=chat-completions`, `LLM_ENDPOINT=https://api.openai.com/v1/chat/completions`, `LLM_MODEL=gpt-5.4-mini`, `LLM_TIMEOUT=2500ms` and private `LLM_API_KEY`. [GPT-5.4 mini](https://developers.openai.com/api/docs/models/gpt-5.4-mini) is a cost-conscious candidate with the required interface. Verify project access and latency. The binary reads only its own LLM key setting. Never place a key in a URL. Redeploy after configuration.
3. Use synthetic customers. [Support](../internal/support/service.go) checks ownership before planning. Only question text and tool schemas go to the provider with system instructions. The private-text filter is heuristic, so never submit personal or sensitive text. The model cannot supply resource identifiers or SQL. The server validates the plan, binds each read to the authorized order and renders facts locally. The planning budget reserves 300 ms of three seconds for local work. Missing key/model, disabled mode, filtered questions, invalid plans, 429s, timeouts and other provider errors use deterministic local classification. Bad provider names and insecure endpoints fail startup.
4. In a quiet environment with one replica, compare `support totals` before and after the assessment script's two questions. For “Where is my order?” expect a snapshot. For “Why is it late?” expect snapshot plus delay evidence. Require `plans` +2, `tools` +3 and no increase in `fallback` or `provider_failures`. HTTP 200 alone cannot establish provider success. Use disabled mode on a separate rehearsal to confirm fallback. Keep the real-provider gate pending until verified.

## External verification from PowerShell

**Run only after authorization.** Start at repository root with a trusted HTTPS origin, no path or trailing query. Use an isolated, empty assessment fleet. Do not share the public mock payment value across environments. The assessment hook is intentionally anonymous and can mint actor JWTs. Restrict the environment's lifetime, monitor issuance and keep it separate from production data and credentials. Do not add a gate that changes evaluator requests. Production uses `EVAL_ENABLED=false` and an independent, high-entropy signing secret.

```powershell
$base = 'https://<backend-domain>'
curl.exe -fsS "$base/livez"
curl.exe -fsS "$base/readyz"
curl.exe -fsS -o NUL "$base/docs"
curl.exe -fsS "$base/openapi.json" | ConvertFrom-Json | Select-Object openapi
# Only on a production-configured service with fixtures disabled
.\scripts\railway-smoke.ps1 -BaseUrl $base
```

For the assessment service set `EVAL_ENABLED=true`, use the required mock value from the brief as `PAYMENT_WEBHOOK_SECRET`, and retain the template rates and ordinary routing. Use a clean PowerShell session. The following prompts avoid literal secrets in command history. The script reads the inherited variable and rejects redirects.

```powershell
$base = 'https://<isolated-assessment-domain>'
$env:PAYMENT_WEBHOOK_SECRET = [Net.NetworkCredential]::new('',(Read-Host 'Assessment webhook secret' -AsSecureString)).Password
.\scripts\railway-smoke.ps1 -BaseUrl $base -Assessment
```

The [executable walkthrough](../scripts/railway-smoke.ps1) contains every request, including exact UTF-8 signing and the SSE reader. It verifies these operations without printing JWTs, payment bodies, answers or coordinates.

| Step | Contract and checks |
|---|---|
| Health and reference | GET `/livez`, `/readyz`, `/docs` interactive HTML, `/openapi.json` method/path coverage including fixture visibility |
| Fixtures | POST `/api/eval/actors` for one customer, restaurant and rider with two slots, near a common pickup |
| Customer | POST `/api/orders` twice using one Idempotency-Key (201, same ID), GET `/api/orders/:id` without and with bearer JWT (401, 200) |
| Payment | POST `/api/payments/webhook` with X-Signature over timestamp, dot and raw bytes. Modified body 401, original 200, replay 409 |
| Preparation and dispatch | POST `/api/riders/:id/location` (204), POST `/api/orders/:id/status` for ACCEPTED then READY, poll GET `/api/riders/:id/offers` and POST `/api/riders/:id/offers/:offerId/accept` with empty body. Assignment leaves status READY |
| Support | POST `/api/support/ask` twice as owner, check READY and assigned rider, verify provider counters separately |
| Stream and completion | GET `/api/orders/:id/track` as owner, snapshot, movement, heartbeat, rider PICKED_UP and DELIVERED, reconnect from the earlier version, replay and terminal snapshot |
| Live bonus | Up to eight invalid authenticated support bodies exercise the default budget without any provider call. Expect 400 then 429 with positive Retry-After |

For the two [simulator profiles](SIMULATOR.md), use **separate fresh assessment environments** from the smoke and each other. Old fleets can capture offers. Never reset shared data. Build once before measurement. Set the matching webhook key in each runner as above. Public HTTP-only runs omit `SIM_DATABASE_URL` and cannot prove database invariants.

```powershell
New-Item -ItemType Directory -Force bin | Out-Null
go build -o bin/simulator.exe ./cmd/simulator
if ($LASTEXITCODE) { throw 'Simulator build failed' }
$baseA = 'https://<fresh-assessment-a-domain>'
$baseB = 'https://<fresh-assessment-b-domain>'
.\bin\simulator.exe -base $baseA -orders 200 -riders 100 -duration 10s -seed 42 -out bin/remote-a.json
if ($LASTEXITCODE) { throw 'Inspect A report' }
.\bin\simulator.exe -base $baseB -orders 300 -riders 100 -duration 120s -seed 42 -out bin/remote-b.json
if ($LASTEXITCODE) { throw 'Inspect B report' }
Get-Content -Raw bin/remote-b.json | ConvertFrom-Json | Select-Object Window,Final,Pending,Failures,Errors,Audits,Violations
```

**SQL audit option** Run the simulator with the SQL setting from the beginning, in place of an HTTP-only run, from an authorized runner that can reach the private database and the public API. A local workstation does not resolve Railway internal DNS by default. Keep database ports private. Use a dedicated read-only login with CONNECT, schema USAGE and SELECT on orders, order_events, offers, payments, outbox, rider_slots, routes and route_stops on that environment's primary. The [query](../cmd/simulator/audit.sql) also reads pg_stat_activity for lock waits, which may be partially visible. The [auditor](../cmd/simulator/audit.go) sets read-only transactions and a five-second statement timeout. It scopes the cohort to this run. A later invocation provisions another fleet.

```powershell
# Use a fresh target for each profile. Supply its matching private read-only DSN.
function Invoke-TomatoAudit {
    param([string]$Origin,[int]$Orders,[string]$Window,[string]$Report)
    $env:SIM_DATABASE_URL = [Net.NetworkCredential]::new('',(Read-Host 'Private audit DSN' -AsSecureString)).Password
    try {
        .\bin\simulator.exe -base $Origin -orders $Orders -riders 100 -duration $Window -seed 42 -out $Report
        if ($LASTEXITCODE) { throw 'Inspect simulator failure before proceeding' }
        $r = Get-Content -Raw $Report | ConvertFrom-Json
        $r | Select-Object Window,Final,Failures,Pending,Audits,Violations,Errors,ActiveHolds,OldestDueMS
        if (!$r.Audits -or $r.ActiveHolds -or $r.Final.Delivered -ne $Orders -or
            @($r.Violations.psobject.Properties).Count -or @($r.Errors.psobject.Properties).Count) { throw 'Incomplete or failed audit' }
    } finally { Remove-Item Env:SIM_DATABASE_URL -ErrorAction SilentlyContinue }
}
Invoke-TomatoAudit $baseA 200 '10s' 'bin/audited-a.json'
Invoke-TomatoAudit $baseB 300 '120s' 'bin/audited-b.json'
Remove-Item Env:PAYMENT_WEBHOOK_SECRET -ErrorAction SilentlyContinue
```

Compare `Window.Assigned` and `Window.Delivered` with `Final` separately. Require no unexpected failures, audit errors, violations, pending work or open holds after drain. Preserve unsuccessful measurements. Close the private session after verification. Record results without customer data.

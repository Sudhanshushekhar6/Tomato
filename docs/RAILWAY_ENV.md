# Railway environment reference

Use the [sanitized backend template](../deploy/railway.env.example) with the [deployment runbook](RAILWAY.md). Copy settings into the service's private Variables editor. Fill the two empty signing secrets **before** applying changes. Generate independent random values in a password manager, e.g. 32 random bytes each rendered as 64 hex characters. Keep backups in an access-controlled secret manager. Resolve references using Railway's [variable picker](https://docs.railway.com/variables). Check private hosts without printing resolved URLs. Never commit a populated template or pass secrets as build arguments.

Defaults below are for the **binary**, including when an optional variable is empty. Native Go does not read a dotenv file. All names and values are case sensitive. Flags accept only `true` and `false`. A dash means no default. See [parser](../internal/platform/config.go), [tokens](../internal/auth/tokens.go), [limits](../internal/httpapi/limits.go), [model](../internal/support/model.go) and [entrypoint](../cmd/tomato/main.go).

## Backend service

| Name | Purpose and format | Required | Default | Railway recommendation | Secret |
|---|---|---|---|---|---|
| `DATABASE_URL` | pgx `postgres://` or `postgresql://` URL with host and database path | All commands | — | `${{Postgres.DATABASE_URL}}`, private writable primary | Yes |
| `REDIS_URL` | `redis://` or TLS `rediss://` URL with host, optional nonnegative database number | Server | — | `${{Redis.REDIS_URL}}`, dedicated private instance | Yes |
| `PORT` | HTTP listener, decimal 1–65535 | Optional | 8080 | Leave unset for automatic injection | No |
| `JWT_SECRET` | HS256 signing key, at least 32 bytes after trimming | Server, admin-token | — | Unique random secret per environment, shared by its replicas | Yes |
| `JWT_ISSUER` | Nonblank issuer string | Server, admin-token | — | `tomato` | No |
| `JWT_AUDIENCE` | Nonblank audience string | Server, admin-token | — | `tomato-api` | No |
| `PAYMENT_WEBHOOK_SECRET` | Nonblank HMAC key distinct from JWT key, exact bytes | Server, simulator, integration | — | Random per environment. Only for isolated evaluation use the exact unescaped value in [the brief](../REQUIREMENTS.md) on both ends | Yes |
| `EVAL_ENABLED` | Flag exposing anonymous fixture creation and documenting it in OpenAPI | Optional | false | false in production, true only in isolated assessment | No |
| `EVAL_MAX_ACTORS` | Per-request total actors, integer 1–2147483647 | Optional, parsed when enabled | 1000 | 1000 | No |
| `EVAL_MAX_SLOTS` | Per-request total rider slots, integer 1–2147483647 | Optional, parsed when enabled | 5000 | 5000 | No |
| `DISPATCH_RADIUS_KM` | Initial search radius, finite number above zero | Optional | 5 | 5 | No |
| `ETA_SPEED_KMH` | Speed for estimates and routing, finite 1–200 km/h | Optional | 20 | 20 | No |
| `BATCHING_ENABLED` | Flag for compatible second orders | Optional | false | false | No |
| `SURGE_ENABLED` | Flag for pressure-aware matching | Optional | false | false | No |
| `LLM_PROVIDER` | `disabled` or `chat-completions` | Optional | disabled | disabled until authorized, then chat-completions for AI assessment | No |
| `LLM_ENDPOINT` | Trusted full HTTPS POST URL without user info, query or fragment | Required for chat-completions even if key absent | — | `https://api.openai.com/v1/chat/completions` for OpenAI | No |
| `LLM_MODEL` | Trimmed, nonempty model identifier | Live calls only | — | `gpt-5.4-mini` if available to the project | No |
| `LLM_API_KEY` | Trimmed bearer credential distinct from both signing keys | Live calls only | — | Restricted project key, seal privately | Yes |
| `LLM_TIMEOUT` | Go duration greater than zero and at most 3s, checked even when disabled | Optional | 2500ms | 2500ms | No |
| `RATE_LIMIT_ENABLED` | Flag for shared token buckets | Optional | true | true | No |
| `RATE_STANDARD` | Authenticated actor, per second, including rider pings and SSE connection opens | Optional | 10,30 | 10,30 | No |
| `RATE_KITCHEN` | Restaurant status changes per actor per second | Optional | 50,600 | 50,600 | No |
| `RATE_WEBHOOK` | Payment notifications per peer IP per second | Optional | 100,500 | 100,500 | No |
| `RATE_ANONYMOUS` | Rejected authentication/role checks per peer IP per second | Optional | 10,30 | 10,30 | No |
| `RATE_SUPPORT` | Support per customer per **minute** | Optional | 10,5 | 10,5 | No |
| `RATE_EVAL` | Fixture creation per peer IP per **minute** | Optional | 10,5 | 10,5 | No |

Rate values are `refill,burst`, two decimal integers from 1 to 100000 without spaces. Parsed only when limits are enabled. Keys include the method and route pattern. Redis enforces buckets atomically. Exhaustion returns 429 and `Retry-After` in seconds. On limiter store failure, support and fixtures return 503. Other budgets use a bounded process-local fallback (8192 buckets per replica). Dependency-dependent operations can still fail. A stream consumes one token on open. The simulator polls at 2.5 Hz per rider and sends a location every five seconds on a separate route.

The application never trims signing material when using it. Avoid stray quotes, newlines and spaces. URL-encode reserved characters in individual credentials when constructing a URL manually. Do not encode an entire reference URL. The migration and replay commands load only `DATABASE_URL`. The admin token command adds the three JWT settings. Keep admin CLI stdout private.

## Other environments

These values are specific to [Compose](../compose.yaml), the [Docker build](../Dockerfile), [simulator](../cmd/simulator/main.go) and README clients. Omit them from Railway backend variables.

| Name | Purpose and format | Required | Default | Recommended use | Secret |
|---|---|---|---|---|---|
| `HTTP_PORT` | Local loopback host port, decimal 1–65535 or 0 for ephemeral | Optional | 8080 | Compose only, container stays on 8080 | No |
| `POSTGRES_PASSWORD` | Local DB password, URL-safe text | Compose | — | Random hex, use private service credentials on Railway | Yes |
| `REDIS_PASSWORD` | Local Redis password, URL and Redis config safe | Compose | — | Random hex, use private service credentials on Railway | Yes |
| `POSTGRES_USER` | Local PostgreSQL role, identifier | Fixed in Compose | tomato | Leave managed by DB service | No |
| `POSTGRES_DB` | Local database name, identifier | Fixed in Compose | tomato | Leave managed by DB service | No |
| `REDISCLI_AUTH` | Local Redis configuration and health CLI password | Injected | REDIS_PASSWORD value | Local Redis container only | Yes |
| `CGO_ENABLED` | Go native linking switch, 0/1 | Fixed in build | 0 | Builder only | No |
| `GOMAXPROCS` | Go logical concurrency, positive integer | Fixed in build/test | 2 | Builder and integration only, leave runtime automatic | No |
| `GOMEMLIMIT` | Go soft memory limit, byte count with unit | Fixed in build/test | 768MiB | Builder and integration only, absent from final stage | No |
| `SIM_DATABASE_URL` | Read-only pgx connection string to assessment primary | Optional, needed for SQL audits | — | Authorized private simulator runner only | Yes |
| `CUSTOMER_TOKEN` | Bearer JWT used in README examples | Example only | — | Session memory only | Yes |
| `ORDER_ID` | Owned UUID used in README examples | Example only | — | Client only, keep private | No |

Compose defaults `JWT_ISSUER` and `JWT_AUDIENCE` to tomato and tomato-api. It constructs the local store URLs, and requires both passwords and both signing keys for normal stack interpolation. Its integration job also gets the webhook key. The native deployment does not need Compose.

## Fixed behavior without application variables

* [HTTP](../cmd/tomato/main.go) always runs Gin release mode on `:<port>`, wildcard IPv4 including 0.0.0.0 and dual stack where supported. There is no environment selector, bind-host switch, TLS termination or trusted-proxy list. [Gin trusts no proxies](../internal/httpapi/router.go). Peer budgets may aggregate users behind an ingress. Do not trust customer-supplied forwarded headers. Body limit 64 KiB, header setting 32 KiB, read header/read/write/idle 5/10/15/60 seconds.
* PostgreSQL pool per process uses 0–16 connections, 3s connect timeout, 5m idle and 30m lifetime. Redis pool and active limit 16, one-second dial/read/write/pool timeouts, no command retries. Pool settings are overwritten in code.
* [Dispatch](../internal/dispatch/service.go) has three consumers per process, relay interval 250 ms, pages up to 32, five-second leases and 30s republish delay. Expiry runs every 500 ms, reconciliation every 10s, reclaim every second for up to 16 messages idle at least 30s. No worker or relay flags. Presence expires at 60s.
* [Tracking](../internal/tracking/hub.go) admits 4096 subscribers per process, polls once a second, coalesces location changes and uses [per-frame flushes](../internal/tracking/stream.go) with three-second write deadlines and 15s comment heartbeats. ETA uses speed above, 1.3 distance multiplier and a two-minute pickup allowance.
* Structured JSON logs go to stderr at the default info threshold. Use Railway logs and resource metrics. No logging toggle, monitoring port or public metrics route. Request logs record route patterns, status, timing and generated request IDs. Protect access to operational IDs. Keep raw payloads, DSNs, coordinates, questions and bearer tokens out of logs.

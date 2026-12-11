# Flux

Self-hosted web analytics: **one Go binary, two embedded database files, no external services.**

Events are stored in **DuckDB**, a columnar database, and account data is stored in **SQLite**. The included Next.js dashboard is called **Flux**. You don't need to run Redis, Postgres, a queue or a cron container. On a single machine it takes about 20k events/s when each request carries one event, and about 40k events/s when requests are batched (see [Performance](#performance)).

![Site overview](docs/images/overview.png)

<details>
<summary>More screenshots</summary>

**Full site overview:** metric cards with change vs the previous period, traffic chart, channels, top pages, countries
![Full overview](docs/images/overview-full.png)

**Sites**
![Sites](docs/images/sites.png)

**Ingest keys per site**
![API keys](docs/images/api-keys.png)

**Landing page**
![Landing](docs/images/landing.png)

The screenshots use seeded demo data. Countries come from GeoIP in a real deployment (see `GEOIP_DB_PATH`).
</details>

## Contents
- [Quick start](#quick-start)
- [Architecture](#architecture)
  - [Components](#components)
  - [Write path](#write-path)
  - [Ring buffer](#ring-buffer)
  - [Flusher](#flusher)
  - [Read path and metric definitions](#read-path-and-metric-definitions)
  - [Data model](#data-model)
  - [Auth and multi-tenancy](#auth-and-multi-tenancy)
  - [Shutdown, durability and failure modes](#shutdown-durability-and-failure-modes)
  - [Design decisions](#design-decisions)
- [Performance](#performance)
- [Benchmarking](#benchmarking)
- [Configuration](#configuration)
- [Operations](#operations)
- [API](#api)
- [Development](#development)
- [Project layout](#project-layout)

## Quick start

```sh
cp .env.example .env    # optional
docker compose up -d --build
```

1. Open http://localhost:3000 and register.
2. Add a site. The dialog switches to a short install guide with ready-to-paste code for **HTML**, **React** (React Router) and **Next.js** (App Router). The site ID and key are already filled in, and custom events are covered too.
3. Paste the code into your site and open it. The guide shows *Receiving data* as soon as the first event arrives.

![Install guide](docs/images/install-guide.png)

The plain HTML version:

```html
<script src="http://localhost:3000/tracker.js"></script>
<script>
  window.analytics = new AnalyticsEngine({ siteId: "…", apiKey: "…", endpoint: "http://localhost:3000/v1/ingest" });
  analytics.trackPageView();
</script>
```

Single-page apps must call `trackPageView()` on every route change; the React and Next.js guides do this. Custom events: `analytics.track("signup", "custom", { plan: "pro" })`.

To run without Docker, start the binary and the dashboard separately (needs Go 1.26 with cgo, see [Development](#development)):

```sh
go run ./cmd/analytics serve -data ./data
cd dashboard && npm ci --legacy-peer-deps && npm run dev
```

## Architecture

### Components

```mermaid
flowchart LR
    subgraph Browser
        T["tracker.js<br/>queues events, sends every 5s"]
        D["Flux dashboard<br/>(Next.js)"]
    end

    subgraph Dashboard container
        N["Next.js server<br/>rewrites /v1/* and /tracker.js"]
    end

    subgraph Engine["analytics binary (one process)"]
        H["HTTP server (Fiber)"]
        I["Ingest handler<br/>validate + enrich"]
        KC["Key cache<br/>60s TTL"]
        R[("Ring buffer<br/>65,536 slots, preallocated")]
        F["Flusher<br/>only DuckDB writer"]
        Q["Stats queries"]
        A["Auth + ownership"]
    end

    subgraph Data["DATA_DIR volume"]
        E[("events.duckdb<br/>raw events")]
        M[("meta.sqlite<br/>users, sessions, sites, keys")]
    end

    T -- "POST /v1/ingest<br/>Bearer site key" --> N
    T -. "or directly to :8080" .-> H
    D -- "cookie" --> N --> H
    H --> I --> R --> F -- "Appender, 1 tx per batch" --> E
    I --> KC --> M
    H --> A --> M
    A --> Q --> E
```

Everything runs in one process. The ingest and read paths share no locks except a brief mutex inside the ring buffer. DuckDB's MVCC lets dashboard queries run while the flusher writes.

| Package | Role |
|---|---|
| `cmd/analytics` | Entry point. `serve` wires everything together; `backup` copies both databases |
| `internal/httpapi` | Routes, cookie sessions, site-ownership middleware, range and limit parsing |
| `internal/ingest` | Ingest handler, `Ring[T]`, key cache, flusher (batching, retries, retention, shutdown drain) |
| `internal/events` | DuckDB schema, the transactional writer, every stats query |
| `internal/meta` | SQLite store for users, login sessions, sites and ingest keys |
| `internal/enrich` | User agent â†’ OS/browser/device/bot, referrer and UTM â†’ source/medium/campaign, IP â†’ country |
| `internal/analytics` | Event payload type, normalization and validation |
| `sdk/tracker` | `tracker.js`, embedded into the binary |

### Write path

```mermaid
sequenceDiagram
    autonumber
    participant B as tracker.js
    participant H as Ingest handler
    participant K as Key cache / SQLite
    participant R as Ring buffer
    participant F as Flusher
    participant E as DuckDB

    B->>H: POST /v1/ingest {events:[1..500]}<br/>Authorization: Bearer key
    H->>K: site for key (cached 60s, misses too)
    alt unknown or revoked key
        H-->>B: 401
    end
    H->>H: per event: normalize, validate, site check (403 on mismatch),<br/>enrich UA/referrer/UTM/GeoIP, drop bots, cap future ts at now+5m
    H->>R: PushBatch(rows), all or nothing
    alt not enough free slots
        H-->>B: 503 Retry-After: 1 (nothing stored, tracker retries)
    else accepted
        H-->>B: 202 {accepted_events, rejected_events, errors}
    end
    Note over R,F: wake when â‰¥10k rows are buffered, or every 1s
    F->>R: Drain(up to 10k) into a reused slice
    F->>E: BEGIN, Appender.AppendRow Ã— n, COMMIT
    alt write fails
        F->>E: ROLLBACK, retry same batch (100ms â†’ 5s backoff)
    end
```

- **Validation happens at the edge.** Invalid events are reported back per index in `errors` and don't block the rest of the batch. Only valid rows reach the buffer.
- **Enrichment runs once, at ingest.** Source, medium, campaign, referrer host, OS, browser, device and country are stored as columns, so queries never parse strings again.
- **Sessions are defined by the tracker.** A session is shared across the visitor's tabs and ends after 30 minutes without events. Visitor and session IDs live in `localStorage`, with an in-memory fallback when storage is blocked. The tracker works on plain-http sites too.
- **Same-site referrers count as direct.** Internal navigation doesn't show up as a "referral" from your own domain. UTM parameters override the referrer.

### Ring buffer

`internal/ingest/ring.go` is a generic `Ring[T]`: a slice allocated once at startup and never grown.

```mermaid
flowchart LR
    subgraph ring["slots[cap]   cap = 2^k, index = counter & (cap-1)"]
        direction LR
        s0["â€¦"] --- s1["tail â†’<br/>oldest"] --- s2["row"] --- s3["row"] --- s4["head â†’<br/>next free"] --- s5["free"] --- s6["â€¦"]
    end
    P["Producers<br/>(HTTP handlers)"] -- "PushBatch: all or nothing" --> s4
    s1 -- "Drain(dst, max)" --> C["Flusher<br/>(single consumer)"]
```

- Capacity is `BUFFER_SIZE` (default 65,536), rounded up to a power of two so the slot index is `i & mask` rather than `%`.
- `head` and `tail` are ever-increasing counters, so `head - tail` is the fill level and wraparound needs no special cases.
- `PushBatch` succeeds only if the whole batch fits. A request is never half-accepted, so a client retrying after a 503 can't create duplicates.
- `Drain` copies into the flusher's reusable slice and zeroes the drained slots, so old strings can be garbage-collected. The DuckDB write happens outside the lock.
- A non-blocking, one-slot `Ready` channel wakes the flusher when the buffer reaches 10k rows, so it doesn't wait for the 1s tick under load.
- Push costs about 29 ns per row with 0 allocations (`go test -bench . ./internal/ingest`).

The buffer turns many small concurrent HTTP requests into a few large sequential writes, which is what DuckDB is fast at. Its fixed size gives explicit backpressure (503) instead of growing memory without limit.

### Flusher

`internal/ingest/flusher.go` is a single goroutine and the **only** DuckDB writer.

```mermaid
stateDiagram-v2
    [*] --> Waiting
    Waiting --> Writing: 1s tick
    Waiting --> Writing: Ready (â‰¥10k buffered)
    Waiting --> Pruning: hourly, if RETENTION_DAYS > 0
    Pruning --> Waiting: DELETE WHERE ts < now - retention
    Writing --> Writing: batch failed: ROLLBACK, back off 100msâ†’5s, retry
    Writing --> Waiting: committed and ring empty
    Writing --> Writing: committed, more buffered
    Waiting --> Draining: context cancelled (SIGTERM)
    Draining --> [*]: ring empty (3 attempts per batch, then log LOST)
```

- **Each batch is one transaction.** A failure rolls back completely, so a retry stores the batch exactly once. Events need no unique index for dedup, which would slow inserts a lot.
- **One writer** means no write-write conflicts and no lock ordering to get wrong.
- **Retention** runs in the same goroutine, so it never races the writer.

### Read path and metric definitions

```mermaid
sequenceDiagram
    participant D as Dashboard
    participant H as HTTP server
    participant M as SQLite
    participant E as DuckDB
    D->>H: GET /v1/sites/:id/overview?from&to (cookie)
    H->>M: session token hash â†’ user
    H->>M: does user own site :id (not deleted)?
    alt not owner
        H-->>D: 404 (existence not revealed)
    end
    H->>E: SQL over raw events in [from, to)
    E-->>H: rows (MVCC snapshot, never blocked by the writer)
    H-->>D: JSON
```

Every number is computed from raw events at query time. There are no rollup tables to drift, double-count or need repair. Sessions are always evaluated over the whole requested range, so the results don't depend on how events were split across batches.

| Metric | Definition |
|---|---|
| Pageviews | `count(*)` of `name = 'pageview'` |
| Visitors | `count(DISTINCT visitor)` |
| Sessions | `count(DISTINCT session)` |
| Bounce rate | share of sessions with â‰¤ 1 pageview |
| Avg session time | mean of `max(ts) âˆ’ min(ts)` per session |
| Source / medium / campaign | taken from the session's **first** event (`arg_min(source, ts)`), so internal navigation never steals attribution |
| Time on page | gap to the next pageview in the same session (`lead(ts)`) |
| Entry page | first pageview of each session |
| Realtime | distinct visitors and pageviews in the last 5 minutes |
| Trend badges | same metric over the previous window of equal length |

The `events` table is append-only and usually ingested in time order, so DuckDB's per-row-group min/max (zone maps) on `ts` let range queries skip old data.

### Data model

```mermaid
erDiagram
    users ||--o{ login_sessions : has
    users ||--o{ sites : owns
    sites ||--o{ ingest_keys : has
    sites ||..o{ events : "site_id (other database)"

    users {
        text id PK
        text name
        text email UK
        text password_hash "bcrypt"
    }
    login_sessions {
        text token_hash PK "sha256 of cookie value"
        text user_id FK
        timestamp expires_at
    }
    sites {
        text id PK
        text user_id FK
        text name
        text url
        timestamp deleted_at "soft delete"
    }
    ingest_keys {
        text id PK
        text site_id FK
        text key_hash UK "sha256, raw key shown once"
        timestamp revoked_at
    }
    events {
        varchar site_id
        varchar event_id
        timestamp ts
        varchar name "pageview or custom"
        varchar host
        varchar path
        varchar title
        varchar ref_host
        varchar source
        varchar medium
        varchar campaign
        varchar country
        varchar os
        varchar browser
        varchar device
        varchar visitor
        varchar session
        varchar props "JSON"
    }
```

- `meta.sqlite` holds the first four tables. It runs in WAL mode with foreign keys on and uses one connection, since the data is small and writes are rare.
- `events.duckdb` holds `events`, a columnar table that is append-only apart from retention deletes.
- Secrets are stored only as hashes: login tokens and ingest keys are SHA-256, passwords are bcrypt. A copy of the database can't be used to log in or send data.

### Auth and multi-tenancy

```mermaid
sequenceDiagram
    participant U as Browser
    participant N as Next.js (same origin)
    participant H as Engine
    participant M as SQLite
    U->>N: POST /v1/auth/login {email, password}
    N->>H: proxied
    H->>M: user by email, bcrypt compare (dummy hash if no user: constant time)
    H->>M: insert sha256(token), expires in 30 days
    H-->>U: Set-Cookie ae_session=token, HttpOnly, SameSite=Lax, Secure if enabled
    U->>N: GET /v1/sites/... (cookie sent automatically)
    N->>H: proxied
    H->>M: token hash â†’ user, user owns site?
```

- **The dashboard never sees a token.** The cookie is `HttpOnly`, so page scripts (including an XSS payload) can't read it.
- **The API is first-party.** Next.js rewrites `/v1/*` to the engine, so the cookie needs no CORS or third-party cookie setup. Only `/v1/ingest` allows `*` CORS, because trackers run on other sites.
- **Ownership is checked against the database on every request.** Sites appear immediately after creation and disappear immediately after deletion. Other users' sites return 404, not 403.
- **Ingest keys are per site.** Deleting a site revokes its keys; the key cache picks that up within 60s.

### Shutdown, durability and failure modes

```mermaid
sequenceDiagram
    participant OS
    participant S as serve()
    participant H as HTTP server
    participant F as Flusher
    participant E as DuckDB
    OS->>S: SIGTERM / SIGINT
    S->>H: ShutdownWithTimeout(10s): stop accepting, finish in-flight
    S->>F: cancel context
    F->>E: drain ring, write remaining batches
    F-->>S: done
    S->>E: CHECKPOINT, close
```

| Event | Outcome |
|---|---|
| `docker compose stop` / SIGTERM | No loss. Every 202-accepted event is written before exit (tested: 2,000 sent, stop, restart, 2,000 stored) |
| DuckDB write error (disk full, I/O) | Batch rolled back and retried with backoff. Meanwhile the ring fills and ingest returns 503, so clients keep their events and retry |
| Burst larger than the buffer | 503 with `Retry-After: 1`. The tracker requeues |
| `kill -9`, power loss | Up to about 1s of buffered, not-yet-written events lost. Committed data is safe (DuckDB WAL) |
| Second process on the same `DATA_DIR` | Refuses to start (DuckDB file lock) |

### Design decisions

| Decision | Why | Cost |
|---|---|---|
| DuckDB for events | Columnar scans over raw events are fast enough to skip rollups entirely, which removes a whole class of correctness bugs | One writer process per file; cgo build |
| SQLite for metadata | Small, transactional, many tiny writes, which DuckDB is bad at | Two files to back up |
| Single process | No queue, no workers, no coordination; easy to run and reason about | Scale up, not out |
| Fixed ring buffer | Predictable memory, zero-allocation push, explicit backpressure | â‰¤1s of loss on hard crash; a disk spill file would remove it |
| Query-time aggregation | Exact numbers, new metrics are just SQL, nothing to backfill | Reads cost more as ranges grow; a `sessions` table maintained by the flusher is the next step if needed |
| Server-side sessions in a cookie | Instant revocation, no stale claims, nothing for JS to steal | One indexed SQLite lookup per request |

## Performance

Measured with k6 against the Docker image (Windows 11, Docker Desktop, 16 vCPU / 7.6 GB shared by k6 *and* the engine). Each step ran 30â€“60s. Every run ended with the stored row count **exactly equal** to the number of events accepted with 202.

**One event per request** (closest to real tracker traffic):

| Target req/s | Achieved | Errors | p99 latency |
|---|---|---|---|
| 5,000 | 5,001 | 0 | 3 ms |
| 10,000 | 9,960 | 0 | 8 ms |
| 20,000 | 19,384 | 0 | 24 ms |
| 30,000 | 22,997 | 0 | 67 ms (CPU-bound, shared with k6) |

**10 events per request:**

| Target events/s | Accepted events/s | 503 rate | p99 latency |
|---|---|---|---|
| 10k | 10k | 0 | 4 ms |
| 20k | 20k | 0 | 5 ms |
| 40k | 38k | 5% | 10 ms (writer-bound) |
| 80k | 52k | 6% | 227 ms |

**Reads under write load:** 10 concurrent dashboards querying a 30-day overview while ingesting 10k events/s over about 1M rows gave p95 158 ms and p99 186 ms, with 0 failures. Engine memory was about 480 MB.

In short, on this machine the engine takes about **20k events/s** sent one per request (limited by HTTP/JSON CPU) and about **40k events/s** in batches (limited by the single DuckDB writer). A dedicated Linux host with the load generator on another machine should do better. Read latency at 100M+ rows hasn't been measured yet.

## Benchmarking

The scripts are in `tests/k6`. Run them inside the compose network so Docker's port forwarding isn't part of the measurement:

```sh
# events/s = RATE Ã— BATCH_SIZE
docker run --rm --network <project>_default -v $PWD/tests/k6:/k6 -w /k6 \
  -e BASE_URL=http://analytics:8080 -e SITE_ID=<id> -e API_KEY=<key> \
  -e SCENARIO=target -e RATE=10000 -e BATCH_SIZE=1 -e DURATION=10m \
  grafana/k6 run ingest.js
```

`read-under-write.js` also needs `SESSION`, the `ae_session` cookie value.

To get numbers you can trust:
1. **Use a fixed arrival rate** (the `target` scenario), not a fixed number of virtual users. With a fixed user count, a slow server slows the load generator too, which hides latency.
2. **Put the load generator on a different machine** or pin them to separate CPUs. Otherwise you are partly measuring k6.
3. **Count a request as successful only if its event is stored.** 202 means "buffered". After a run, compare `accepted_events` from k6 with the site's stored pageviews. They must be equal.
4. **Treat 503 as the throughput limit, not as noise.** Real capacity is the highest rate that holds for minutes with zero 503s.
5. **Use realistic batch sizes.** The tracker sends one visitor's queue every 5s, usually 1â€“3 events. Batches of 10 flatter the numbers.
6. **Run long:** 10 minutes or more catches checkpoint pauses and memory creep. The 65k-event buffer can hide a slow writer for a few seconds.
7. **Measure reads against a large table** (tens of millions of rows) while ingest is running. Read cost grows with the rows in the date range.
8. **Kill tests:** SIGTERM mid-run must lose nothing, and `kill -9` should lose at most about 1s.

## Configuration

Settings are read from flags first, then environment variables, then a `-config` file of `KEY=VALUE` lines, then defaults.

| Variable | Flag | Default | |
|---|---|---|---|
| `DATA_DIR` | `-data` | `data` | Directory for `events.duckdb` and `meta.sqlite` |
| `LISTEN_ADDR` | `-listen` | `:8080` | |
| `GEOIP_DB_PATH` | `-geoip` | | MaxMind GeoLite2 Country/City `.mmdb`. Without it, countries show as Unknown |
| `RETENTION_DAYS` | | `0` (keep forever) | Events older than this are deleted hourly |
| `BUFFER_SIZE` | | `65536` | Ring buffer slots, rounded up to a power of two |
| `SECURE_COOKIES` | | `false` | Set to `true` when served over HTTPS |
| `PROXY_HEADER` | | | e.g. `X-Forwarded-For`. Set it **only** behind a trusted proxy, otherwise clients can spoof their IP and country |
| `ANALYTICS_API_URL` | | `http://localhost:8080` | Dashboard, at build time: where Next.js proxies `/v1/*` |
| `NEXT_PUBLIC_ANALYTICS_URL` | | dashboard origin | Dashboard, at build time: origin used in the tracking snippet |

## Operations

**Backup.** DuckDB allows one process per file, so stop the server first:

```sh
docker compose stop analytics
docker compose run --rm analytics backup /data/backup-$(date +%F)
docker compose start analytics
```

This writes `meta.sqlite` (via `VACUUM INTO`) and `events/` (DuckDB `EXPORT DATABASE`: Parquet plus `schema.sql`/`load.sql`). To restore, put `meta.sqlite` back and run `IMPORT DATABASE 'events'` in DuckDB.

**Upgrades.** Schemas use `CREATE â€¦ IF NOT EXISTS` and are applied on startup.

**Sizing.** Memory is about the ring buffer (`BUFFER_SIZE` Ã— row size) plus DuckDB's cache, roughly 0.5 GB under load in the tests above. Disk use is the columnar events file. Retention keeps it bounded.

**Health.** `GET /health` returns 200 when the process is up.

## API

Ingest authenticates with `Authorization: Bearer <site key>`. Everything else uses the `ae_session` cookie set by login. Errors are `{"error": "â€¦"}`.

| Method & path | Notes |
|---|---|
| `POST /v1/ingest` | `{"events":[â€¦]}`, 1â€“500 events. `202` with per-event `errors`, `401` bad key, `403` site mismatch, `503` buffer full |
| `POST /v1/auth/register` | `{name, email, password}`, password 8â€“72 chars. Sets the cookie |
| `POST /v1/auth/login` / `POST /v1/auth/logout` / `GET /v1/auth/me` | |
| `GET /v1/sites`, `POST /v1/sites` | Creating a site returns its first ingest key (shown once) |
| `DELETE /v1/sites/:site_id` | Soft delete and revoke its keys |
| `GET /v1/api-keys`, `POST /v1/create-api-key`, `PUT /v1/revoke-api-key` | |
| `GET /v1/sites/:site_id/overview` | Totals and timeseries. `?from&to` (RFC3339, â‰¤ 2 years), `&interval=hour\|day` |
| `GET /v1/sites/:site_id/pages` Â· `sources` Â· `countries` Â· `devices` | Same range params, `&limit=1..1000`. `devices` takes `&by=device\|browser\|os` |
| `GET /v1/sites/:site_id/realtime` | Last 5 minutes |
| `GET /tracker.js`, `GET /health` | |

Event fields: `visitor_id`, `session_id`, `event_name` (`page_view` or custom), `event_type`, `occurred_at` (RFC3339), `page_url`, `page_path`, optional `referrer`, `user_agent`, `properties`. `event_id` and `site_id` are filled in if missing.

## Development

DuckDB's Go driver uses cgo, so you need Go 1.26 and a C compiler:

```sh
CGO_ENABLED=1 go test -race ./...
go run ./cmd/analytics serve
cd dashboard && npm ci --legacy-peer-deps && npm run dev
```

- **Tests** need no services. DuckDB runs in memory and SQLite uses a temp file. They cover a session-correctness fixture (a session split across two writes still counts once, with exact bounce and duration), all-or-nothing batches, ring wraparound and concurrency, the flusher's retry-exactly-once behaviour, and an end-to-end HTTP test (ownership, deletion, logout).
- **Windows:** MinGW fails to link DuckDB when the user path contains a space. Run Go inside `golang:1.26-bookworm` with the repo mounted instead.
- `--legacy-peer-deps` is needed because `react-simple-maps` declares React â‰¤ 18.
- CI (`.github/workflows/ci.yml`) runs vet, build, `go test -race`, golangci-lint, and a dashboard type-check and build.

## Project layout

```
cmd/analytics/        serve, backup
internal/
  httpapi/            routes, cookie auth, ownership
  ingest/             ring.go, ingest.go (handler, key cache), flusher.go
  events/             schema.sql, store.go (writer), queries.go (stats)
  meta/               schema.sql, meta.go (SQLite)
  enrich/             UA, referrer, UTM, GeoIP
  analytics/          event payload + validation
  config/             flags > env > file > defaults
sdk/tracker/          tracker.js (embedded)
dashboard/            Flux, the Next.js dashboard
tests/k6/             load tests
docs/images/          screenshots
```

The other files in `docs/` describe the previous Postgres/Redis design and are kept for history.

# Analytics Engine — Backend System Design

> Version 1.0 — August 2026
> Scope: Go backend (`cmd/`, `internal/`, `infra/`) of `github.com/AgnivaSengupta/analytics-engine`. The React dashboard is covered only where it consumes the API.

---

## 1. Overview

The Analytics Engine is a self-hosted web-analytics platform (in the style of Plausible/Fathom) that ingests browser events via a JS tracker SDK, processes them asynchronously, stores them in PostgreSQL, and serves aggregated dashboard queries.

Key properties:

- **Asynchronous ingestion** — the API acknowledges events in milliseconds by buffering to Redis; all heavy work (enrichment, GeoIP, writes, aggregation) happens in separate workers.
- **Two-stage batching** — in-process channel buffer (10,000 events) → Redis list → worker batches of 500 flushed to Postgres every 5 s.
- **Pre-aggregation** — six `agg_*` daily/hourly tables plus a dirty-range work queue keep dashboard queries fast; a live tail over raw `events` preserves freshness.
- **Idempotency & durability** — event-level dedup via `UNIQUE(site_id, event_id)`, dead-letter table for poison messages, retry with backoff at every hop.

### Components at a glance

| Component | Binary | Responsibility |
|---|---|---|
| API server | `cmd/api` | Ingestion endpoint, auth, site/API-key management, dashboard query API, health/metrics |
| Worker | `cmd/worker` | Redis consumer: validate → enrich (UA, GeoIP, source) → batched Postgres writes |
| Cron | `cmd/cron` | Scheduled rollups, reconciliation, cleanup, draining `aggregate_work_queue` |
| Migrate | `cmd/migrate` | Ordered SQL migrations with advisory locking |
| Backfill | `cmd/backfill` | Re-run rollup builders over an explicit time window |
| Redis | — | Durable ingestion queue only (list `analytics_queue`) |
| PostgreSQL 16 | — | Single source of truth: raw events, canonical events, sessions/visitors, aggregates, auth |
| HAProxy | `infra/haproxy` | L7 load balancer in front of N API replicas |

---

## 2. High-Level Architecture

```
                        ┌────────────────────────────────────────────────┐
 Browser ──tracker.js──▶│  HAProxy (:8080)  ── roundrobin ── api × N     │
 (5s flush batches)     │                         │ Fiber :8080         │
                        └─────────────────────────┼──────────────────────┘
                                                  │ EnqueueBatch
                                       In-process buffer (chan, cap 10,000)
                                                  │ batch 500 / 100 ms
                                                  ▼
                                          Redis list `analytics_queue`
                                                  │ BLPop (worker)
                                                  ▼
                        ┌──────────────── Worker ────────────────────────┐
                        │ parse → validate → enrich (UA / GeoIP / source)│
                        │  ├─ failures → dead_letter_events              │
                        │  └─ pgx.Batch (tx):                           │
                        │      raw_events, events (dedup), visitors,    │
                        │      sessions, aggregate_work_queue            │
                        └───────────────────────┬────────────────────────┘
                                                ▼
                                         PostgreSQL 16
                          ▲                      ▲
                          │ read                 │ rollups / reconcile / cleanup
                ┌─────────┴────────┐   ┌─────────┴─────────┐
                │ API query layer  │   │ Cron + work queue │
                │ agg_* UNION live │   │ (SKIP LOCKED)     │
                └──────────────────┘   └───────────────────┘
```

Data flow, end to end:

1. **Client** — `tracker.js` queues events in the browser, flushes every 5 s / 10 events / tab-hide (`keepalive`), with `visitor_id` (localStorage) and `session_id` (sessionStorage).
2. **Ingest** — `POST /v1/ingest` with a public API key → scope check, normalization, validation → 202 with per-event accept/reject, or 503 `backpressure` if the buffer is full.
3. **Queue** — Batcher goroutine RPushes 500-event batches (or 100 ms tick) to Redis.
4. **Process** — Worker computes enrichment in memory, then executes one transactional `pgx.Batch` per 500 events (5 statements each) with retry on transient PG errors.
5. **Aggregate** — Every insert marks a dirty range; cron drains `aggregate_work_queue` every minute and rebuilds the affected windows in the `agg_*` tables; scheduled jobs rebuild full windows, reconcile counts, and clean up raw payload retention.
6. **Query** — Dashboard API reads `agg_*` tables up to the current boundary and UNIONs a live tail from `events`.

---

## 3. Services in Detail

### 3.1 API Server (`cmd/api/main.go`, Fiber v2)

Configuration via environment: `JWT_SECRET` (required, fatal if unset), `DB_DSN` (default `postgres://postgres:password@localhost:5432/analytics?sslmode=disable`), `REDIS_DSN`. Listens on `:8080`. Body limit 4 MB. Middleware: `recover`, `cors` (origins `*`; GET/POST/PUT/PATCH/DELETE/OPTIONS).

**Routes**

| Group / route | Auth | Purpose |
|---|---|---|
| `GET /health` | none | Liveness + buffer/queue depth + metrics snapshot; 503 if Redis degraded (used by HAProxy) |
| `GET /metrics` | none | JSON counters (requests, accepted/rejected events, etc.) |
| `GET /tracker.js` | none | Serves the SDK statically |
| `POST /v1/auth/register` · `login` · `refresh` · `logout`, `GET /v1/auth/me` | — | User auth (§6) |
| `POST /v1/ingest` (batch), `POST /v1/ingest/events` (single) | Public API key | Event ingestion |
| `GET /v1/sites/:site_id/{overview,realtime,pages,sources,countries}` | JWT | Dashboard queries; `from`/`to` RFC3339, `interval` day\|hour, `limit` (default 100) |
| `POST /v1/sites`, `GET /v1/sites`, `DELETE /v1/sites/:site_id` | JWT | Site lifecycle (soft delete + key revocation in one tx) |
| `POST /v1/create-api-key`, `GET /v1/api-keys`, `PUT /v1/revoke-api-key` | JWT | Key management |

**Ingestion handler pipeline** (`handleNormalizedPayload`): record metrics → assert site scope (every event's `site_id` must match the key's site) → normalize (fill `received_at`, client IP, User-Agent, `schema_version=1`) → validate per event → JSON-marshal accepted events → `EnqueueBatch`. Partial acceptance is supported: the response lists `accepted_events` and `rejected_events` with per-index reasons.

**Backpressure model** — the only overload protection is the bounded in-process buffer. If fewer than a batch's worth of slots remain, the whole batch is rejected with 503 `backpressure`. There is no HTTP-level rate limiting.

### 3.2 Worker (`cmd/worker/main.go`)

Constants: `batchSize=500`, `batchTimeout=5s`, `processAttempts=3`, `retryBaseBackoff=200ms`. Loads MaxMind GeoLite2-City from `GEOIP_DB_PATH` (default `data/GeoLite2-City.mmdb`). Runs until SIGINT/SIGTERM.

Loop per message: `BLPop analytics_queue` (1 s timeout) → **compute phase** (parse, validate, enrich — no DB I/O) → accumulate into a batch → **I/O phase** every 500 events or 5 s.

- Compute-phase failures go to `dead_letter_events` with reason prefixed `parse_failed:` / `validation_failed:` / `enrichment_failed:`.
- I/O phase: one `pgx.Batch` in a single transaction with 3 retry attempts for retryable Postgres error classes (`08*` connection, `40*` transaction, `53*` resource, context deadline).

**Enrichment** (added to `event.Context`):

| Field | Derivation |
|---|---|
| `os_name`, `device_type` | Parsed from User-Agent (`mssola/user_agent`); mobile/desktop |
| `geo_country` | MaxMind GeoLite2 lookup on client IP; loopback → "Local" |
| `source`, `medium` | UTM override, else referrer-host rules: none → `direct`/`none`; google/bing → `organic`; twitter/linkedin → `social`; otherwise host/`referral` |
| `campaign` | `utm_campaign` |
| `referrer_host` | Hostname of referrer URL |

**Per-event statements in the write batch (5):**

1. `INSERT INTO raw_events` — immutable JSONB payload (audit/source of replay)
2. `INSERT INTO events ... ON CONFLICT (site_id, event_id) DO NOTHING` — canonical, idempotent
3. Upsert `visitors` (`UNIQUE(site_id, visitor_id)`)
4. Upsert `sessions` (`UNIQUE(site_id, session_id)`) — landing page, referrer, device/os/geo/source/medium/campaign, `started_at`/`ended_at`
5. `INSERT INTO aggregate_work_queue` (status `pending`) — marks the hour dirty for rollups

### 3.3 Cron (`cmd/cron/main.go`, robfig/cron)

- **Every minute** — drains `aggregate_work_queue`: claims up to 250 rows with `FOR UPDATE SKIP LOCKED`, computes the dirty time range, runs all aggregate builders over it, marks rows `processed`/`failed` (with `attempt_count`, `last_error`).
- **Aggregate builders** — `agg_site_hourly` every 5 min; `agg_site_daily`, `agg_page_daily`, `agg_source_daily` on schedule; `agg_device_daily`, `agg_geo_daily` every 15 min.
- **Reconciliation** — at :20 and :50, recount event/session/visitor totals against `events` and repair drift; runs logged to `reconciliation_runs`.
- **Cleanup** — at :45, retention pruning of `raw_events` (aggregates and `events` retained).

### 3.4 Migrate & Backfill

- `cmd/migrate` — standalone runner tracking applied versions in `schema_migrations`, serialized across replicas with `pg_advisory_lock(73422191)`. Runs as a one-shot compose service before api/worker/cron.
- `cmd/backfill` — ops CLI to rebuild rollups over `-from/-to` with `-builders all` or a named subset; uses the same `RunBuilder` code path as cron.

---

## 4. Data Model (PostgreSQL)

Migrations live in `infra/migrations` (`000001`–`000007`). Migration `000001` is a legacy post-centric schema (`analytics_events`, `hourly/daily/monthly/yearly_stats`) that is superseded but still present.

### 4.1 Event path

| Table | Grain / constraint | Notes |
|---|---|---|
| `raw_events` | one per accepted message | JSONB payload, `source_type` browser\|server; immutable; cleaned up on retention |
| `events` | `UNIQUE(site_id, event_id)` | Canonical, enriched event; indexed on (site, occurred_at), (site, session_id), (site, visitor_id) |
| `visitors` | `UNIQUE(site_id, visitor_id)` | First/last-seen rollup |
| `sessions` | `UNIQUE(site_id, session_id)` | Landing page, referrer, device/os/geo/source/medium/campaign, started/ended at; powers bounce rate & duration |
| `dead_letter_events` | — | Poison messages with reason, for inspection/replay |

`event_id` is generated server-side as `evt_` + 16 random bytes hex.

### 4.2 Aggregates

`agg_site_hourly`, `agg_site_daily`, `agg_page_daily`, `agg_source_daily`, `agg_device_daily`, `agg_geo_daily` — each keyed by (site, day or hour, dimension) with counters (events, pageviews, visitors, sessions). Fully rebuilt from `events` by builders (delete-range + reinsert), which makes them safe to reconstruct via backfill or reconciliation.

### 4.3 Operational

- `aggregate_work_queue` — status `pending/processing/processed/failed`, `attempt_count`, `last_error`; claimed with `FOR UPDATE SKIP LOCKED`.
- `reconciliation_runs` — audit log of recount/repair jobs.

### 4.4 Auth

- `users` — bcrypt (cost 12), unique email.
- `sites` — UUID PK, soft `deleted_at`.
- `api_keys` — SHA-256 `key_hash` UNIQUE, `key_type='public'`, `revoked_at`; partial indexes skip revoked rows. Key shown once at creation.
- `refresh_tokens` — token_hash (SHA-256), `expires_at`, `revoked_at`.

Redis holds **no persistent state** — it is a queue only (`analytics_queue` list). Postgres is the single source of truth.

---

## 5. Query Layer (`internal/query`)

**Hybrid aggregate + live-tail pattern** (`windows.go`): pre-aggregated `agg_*` tables cover everything up to the current hour/day boundary (`aggregateWindowEnd`); the live tail from `liveWindowStart` (current partial window) is computed directly from `events`; the two halves are UNIONed. Queries stay index-bounded and fast while remaining fresh to within the live window.

| Function | Source tables | Output |
|---|---|---|
| `GetOverview` | `agg_site_daily`/`agg_site_hourly` + `sessions` + live `events` | Timeseries by interval; totals: visitors, sessions, bounce rate (`ended_at = started_at`), avg session duration |
| `GetRealtime` | `events` (last 30 min) | Active visitors, recent pageviews/events, top 10 pages, top referrers |
| `GetPages` | `agg_page_daily` + live | Top pages by pageviews |
| `GetSources` | `agg_source_daily` + live (`context->>'source'/'medium'/'campaign'/'referrer_host'`, defaults direct/none) | Top traffic sources |
| `GetCountries` | `agg_geo_daily` + live (`context->>'geo_country'`) | Top countries |

Known gaps (documented for accuracy): `GetPages` scans `SUM(sessions)` into `TopPage.EntryCount` and leaves `AvgTimeSeconds` at 0 — entry count and average time on page are not yet truly computed.

---

## 6. Authentication & Authorization (`internal/auth`)

**User auth** — email/password (bcrypt 12). Login issues:

- **Access token**: JWT HS256, 15-min TTL, `Claims{UserID, SiteIDs []string}` (site list re-read from DB at issue/refresh).
- **Refresh token**: opaque 32-byte hex, stored SHA-256-hashed, 7-day expiry; rotated on refresh, revoked on logout.

**Ingest auth** — `Authorization: Bearer <public API key>`; SHA-256 lookup in `api_keys` resolves the bound site into `c.Locals("authed_site")`; `AssertSiteScope` enforces each event's `site_id` matches. Creating a site auto-creates a "Default Key" in the same transaction.

**Query auth** — `QueryAuthMiddleware` verifies the JWT with an HMAC-method guard (prevents alg-confusion attacks); if the route carries `:site_id` it must appear in the `SiteIDs` claim, else 403.

Site deletion is a single transaction: soft-delete the site and revoke all its API keys.

---

## 7. Reliability, Durability, Consistency

| Concern | Mechanism |
|---|---|
| Ingestion backpressure | Bounded 10,000-event channel; 503 `backpressure` when full |
| API→Redis delivery | 3 retries, 200 ms × attempt backoff, 5 s timeout per RPush |
| Queue durability | Redis list (survives API restarts); messages lost only if Redis itself is lost |
| Poison messages | `dead_letter_events` with reason; never block the pipeline |
| Duplicate events | `UNIQUE(site_id, event_id)` + `ON CONFLICT DO NOTHING` |
| Write atomicity | One transaction per 500-event batch (all-or-nothing) |
| Transient DB errors | 3 retries on error classes 08*/40*/53* and deadlines |
| Rollup correctness | Dirty-range work queue (exact, minute-latency) + scheduled full-window rebuilds + periodic reconciliation against `events` |
| Rebuildability | `raw_events` (replayable) + deterministic builders + `cmd/backfill` |
| Migration safety | Versioned migrations under advisory lock |
| Graceful shutdown | SIGINT/SIGTERM handling in worker; batcher flushes on ctx cancel |

## 8. Deployment & Operations

- **Docker** — multi-stage build (golang:1.25-alpine) producing five binaries; per-service alpine targets; the API image bundles `sdk/`.
- **docker-compose** — `redis`, `postgres:16-alpine` (volume `postgres_data`, healthcheck), one-shot `migrate`, `api` (horizontally scalable; worker replicas commented at 5), `haproxy:2.9` LB publishing 8080 over up to 10 API backends (health check `GET /health`), `cron`; bridge network `analytics_net`.
- **GeoIP** — MaxMind GeoLite2-City mmdb baked/mounted at `data/GeoLite2-City.mmdb`; must be refreshed periodically.
- **Observability** — `/health` (deep, Redis-aware) and `/metrics` (JSON counters). No Prometheus/OpenTelemetry yet.
- **Load testing** — `loadtest.js`, `loadtest-5k.js`, plus `benchmarks/` harness (`ingest.js`, `read-under-write.js`) with a runbook.
- **Config** — `.env.example`: `DB_DSN`, `POSTGRES_*`, `REDIS_DSN`, `BASE_URL`, `JWT_SECRET`.

## 9. Technology Choices (go.mod)

Fiber v2 (HTTP), pgx/v5 (Postgres, pooling + batching), go-redis v9 (queue), golang-jwt v5 (auth), robfig/cron v3 (scheduling), bcrypt (passwords), mssola/user_agent + oschwald/geoip2-golang (enrichment). Go 1.25.

## 10. Design Trade-offs & Known Limitations

1. **Redis as queue** — simple and adequate at this scale, but at-most-once delivery from RPush onward: a Redis flush/failure loses queued events. Kafka/NATS JetStream or Redis Streams with AOF + consumer groups would give stronger guarantees.
2. **No rate limiting / open CORS** — fine for a trusted deployment; a public deployment needs per-key rate limits and origin restrictions.
3. **Single Postgres for OLTP + analytics** — the hybrid aggregate pattern mitigates read cost, but very high event volumes would eventually justify ClickHouse/ColumnStore for `events`. Schema is already separated (`raw_events` vs `events` vs `agg_*`) to allow that migration.
4. **Enrichment is coupled to the worker** — GeoIP DB updates require worker restarts; source-derivation rules are hardcoded. Extracting to a configurable pipeline stage would ease evolution.
5. **Metrics counters are per-process** — with N API replicas behind HAProxy, `/metrics` shows only one instance's view.
6. **Legacy schema (migration 000001)** still present; safe to drop in a future migration.
7. **Query layer gaps** — entry count / avg time on page placeholders (§5).

## 11. Future Work (suggested)

- Per-API-key rate limiting; configurable CORS origins.
- Redis Streams or Kafka for at-least-once queue delivery; DLQ replay tooling.
- Prometheus metrics endpoint and tracing (OpenTelemetry).
- ClickHouse (or TimescaleDB continuous aggregates) for the raw event tail at scale.
- Realtime via SSE/WebSocket instead of dashboard polling.
- `GET /v1/sites/:site_id/devices` endpoint to expose the already-built `agg_device_daily` table.

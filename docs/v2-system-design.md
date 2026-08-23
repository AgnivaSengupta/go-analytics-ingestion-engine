# Analytics Engine v2 — Ground-Up System Design

> Working title: **"Kestrel"** (placeholder — pick before launch)
> Positioning: open-source, privacy-first web analytics for solo developers and small teams.
> Blazingly fast on a $5 VPS. One binary. One file. Zero moving parts.
> Diagrams: [v2-diagrams.md](./v2-diagrams.md) (Mermaid, renders on GitHub / mermaid.live)

---

## 1. Vision & Positioning

### 1.1 Target user

A solo developer or small team who wants Plausible-quality analytics without Plausible-weight infrastructure. They will run this on the smallest VPS they own, next to their app, and never think about it again.

### 1.2 The pitch in one line

```bash
docker run -p 8080:8080 -v kestrel-data:/data ghcr.io/you/kestrel:latest
# open http://localhost:8080 → create admin → add site → paste one <script> tag
```

### 1.3 Competitive positioning

| | Plausible | Umami | **Kestrel (this)** |
|---|---|---|---|
| Runtime deps | ClickHouse + Postgres + Elixir app + mailer | Postgres/MySQL + Node | **None (embedded SQLite) → optional Postgres** |
| Deploy size | ~6 containers | 2 containers | **1 container / 1 binary** |
| RAM at idle | ~1–2 GB | ~300 MB | **< 60 MB target** |
| Write path | CH MergeTree, async | sync Postgres rows | **batched tx with write-time aggregation** |
| Uniques at range | CH `uniq` (approx.) | SQL `COUNT(DISTINCT)` (slow at scale) | **merged HLL sketches (approx., instant)** |
| Cookieless | yes | option | **default** |
| Language | Elixir | TypeScript | **Go — single static binary, ~10 MB** |

### 1.4 Non-goals (v1.0)

- Session replay, heatmaps, form analytics
- ML/anomaly detection
- Multi-region / federation
- Real-time collaboration

---

## 2. Design Principles

1. **One binary, boring tech.** Everything embedded: HTTP server, tracker JS, dashboard SPA, storage, scheduler, migration runner. No Redis/Kafka/CH required to start. SQLite is the default database.
2. **Pay for reads at write time.** Aggregates are maintained in the same transaction as event inserts. Dashboards read pre-computed tables only. No cron-driven rollup lag, no live-tail UNIONs.
3. **Correct-enough uniques, exactly-correct totals.** Totals from integer counters (exact). Unique visitors from merged HyperLogLog sketches (±2%, instant over any range) with an exact fallback for drill-downs.
4. **Privacy is the default, not a toggle.** Cookieless identity, no PII columns, no query strings unless allowlisted, Do-Not-Track honored, IP never stored.
5. **Scale up, don't rewrite.** Every subsystem is behind an interface with two implementations: embedded (SQLite, in-process) and distributed (Postgres, queue, N nodes). Same binary, config flag.
6. **Measure speed or lose it.** Performance budgets in the design, benchmarks in CI.

---

## 3. Architecture Overview

```
                          ┌─────────────────────────── single Go binary ───────────────────────────┐
                          │                                                                        │
 Browser ──/js/script.js──▶  HTTP Server (Fiber, :8080)                                             │
   │                      │   ├── GET  /js/script.js        tracker SDK (go:embed, ~1 KB gzip)     │
   │   POST /api/event     │   ├── POST /api/event          ingest (public key, HMAC-optional)      │
   └───────────────────────▶  ├── /ui/*                      dashboard SPA (go:embed)              │
                          │   ├── /api/v1/stats/*          query API (JWT)                        │
                          │   │   ├── /api/v1/sites|keys   management                             │
                          │   │   ├── /healthz /readyz /metrics (Prometheus)                     │
                          │   └── /admin/pprof              (token-gated)                         │
                          │                                                                        │
                          │  Ingest Pipeline (per API node)                                        │
                          │   validate → enrich (UA, geo, bot filter, source) → identity hash      │
                          │        │                                                               │
                          │   In-memory spool (bounded, 10k)  ──overflow──▶ 503 backpressure       │
                          │        │  batch 500 / 200 ms                                               │
                          │        ▼                                                               │
                          │  Batch Writer (single writer goroutine)                                │
                          │   one transaction per batch:                                           │
                          │     1. dedup-insert events                                              │
                          │     2. upsert sessions (server-side sessionization)                     │
                          │     3. upsert agg_hourly_*  (counters + HLL visitor sketches)           │
                          │     4. dead-letter rejects                                              │
                          │        │                                                               │
                          │        ▼                                                               │
                          │  Storage driver ──┬── SQLite (WAL, ./data/kestrel.db)   [default]      │
                          │                    └── Postgres (pgx pool)             [scale-out]    │
                          │                                                                        │
                          │  Background (internal scheduler, no cron container)                     │
                          │   ├── aggregate compactor   (hourly → daily after 48 h)                │
                          │   ├── reconciler            (recount trailing 48 h from events)        │
                          │   ├── retention pruner      (raw events, dead letters)                 │
                          │   └── realtime engine        (in-memory 60-min sliding window)         │
                          └────────────────────────────────────────────────────────────────────────┘
```

Distributed mode (opt-in, same binary): spool output goes to a Redis Stream instead of the local writer; dedicated worker processes (`kestrel worker`) consume with consumer groups and acks; storage is shared Postgres. Sharding key: `site_id`.

---

## 4. Components

### 4.1 HTTP server

Fiber v2 (fasthttp), `BodyLimit` 1 MB, per-route timeouts. CORS restricted to configured dashboard origins (never `*`). Static assets from `go:embed`: tracker and the compiled dashboard SPA. TLS terminated by a reverse proxy (documented Caddy/nginx snippets); built-in autocert later.

**Rate limiting from day one** — token-bucket per API key (ingest) and per IP (auth routes), configurable, default generous (e.g., 2,000 req/min/key). Backpressure remains as a second line: bounded spool → 503 with `Retry-After`.

### 4.2 Tracker (`/js/script.js`)

- ~1 KB gzipped, zero dependencies, MIT, served first-party from the engine (ad-blocker resistant), also published to npm.
- Cookieless by default: no localStorage, no cookies. Identity is server-computed.
- Auto pageviews + SPA support (History API hook), custom events:
  `kql('event', 'signup', { plan: 'pro' })`
- Transport: `sendBeacon` → `fetch keepalive` fallback; flush every 10 s or 20 events; flush on `visibilitychange`.
- Honors `navigator.doNotTrack` and an opt-out cookie (documented, per-site toggle).

### 4.3 Ingest & enrichment

Single endpoint `POST /api/event` (batch of ≤ 50). Auth: `Authorization: Bearer <public key>` (SHA-256-hashed lookup, as v1) **or** HMAC-SHA256 body signature for server-side senders (timestamped, replay-protected).

Enrichment is pure, allocation-light, table-driven (kept from v1, made pluggable):

| Stage | Notes |
|---|---|
| Parse & schema-validate | `schema_version` field from day one; strict per-field length caps |
| Bot filter | UA regex set (~200 bot patterns, embedded, weekly-updated list) + optional known-bot CIDR skip; filtered events counted, not stored |
| UA parse → os, browser, device | embedded device-detector-style rules, no CGO |
| GeoIP → country (region/city optional) | **optional**: if no `.mmdb` present, country is null and dashboards hide the tab. GeoLite2 via download script (license forbids bundling) |
| Source/medium/campaign | same derivation as v1 (UTM > referrer rules), plus query-string stripping unless param allowlisted |
| Identity | see §6 |
| Sessionize | server-side, see §6.2 |

### 4.4 Spool & batch writer

- Bounded in-memory spool (default 10,000 events) → **single writer goroutine** (SQLite is single-writer anyway; in Postgres mode, one writer per node).
- Commit every 500 events or 200 ms, whichever first. Each commit is one transaction (§5).
- Durability dial: `storage.durability = relaxed | balanced | strict`
  - *relaxed*: commit + WAL, fsync on OS schedule (crash may lose the last few seconds — fine for analytics)
  - *balanced* (default): fsync per batch commit; worst-case loss = the in-memory spool (≤ 200 ms)
  - *strict*: synchronous per-request ack (for compliance-keen users; throughput ~5k/s)
- On overflow: 503 backpressure (never block the HTTP goroutines).

### 4.5 Background jobs (embedded scheduler)

No `cron` container. A goroutine-based scheduler (robfig/cron) runs:

| Job | Cadence | Purpose |
|---|---|---|
| Compactor | hourly | Merge `agg_*_hourly` rows older than 48 h into `agg_*_daily` (HLL sketches merge losslessly), delete the hourly rows. Bounds aggregate storage. |
| Reconciler | every 15 min | Recount the trailing 48 h of aggregates from `events`; repair drift (protects against bugs, clock skew, late events). Results logged to `reconciliation_runs`. |
| Retention pruner | daily | Delete raw `events` older than `retention_days` (default 180; aggregates kept forever). Dead letters older than 30 d. |
| Session finalizer | every 5 min | Close sessions idle > 30 min (writes bounce/duration outcomes). |

Crash safety of jobs: each is idempotent (range-delete + rebuild, or upsert), so a killed job just re-runs.

### 4.6 Realtime engine

In-memory only: per site, a ring of 60 one-minute buckets holding {pageviews, events, small visitor HLL, top-pages counters}. Served entirely from RAM (`/api/v1/stats/realtime`). Lost on restart — acceptable and documented.

---

## 5. Data Model

Portable ANSI-ish SQL, executed identically on SQLite (default) and Postgres (scale mode). One migration set, one runner (kept from v1: `schema_migrations` + advisory lock; SQLite uses a file lock).

### 5.1 `events` (raw, append-mostly)

```sql
CREATE TABLE events (
  site_id     BLOB        NOT NULL,
  id          BLOB        NOT NULL,          -- evt_<16 random bytes>, client- or server-generated
  name        TEXT        NOT NULL,          -- 'pageview' | custom event name (≤ 64 chars)
  -- page
  host        TEXT        NOT NULL,
  path        TEXT        NOT NULL,
  title       TEXT,                          -- ≤ 200 chars
  -- acquisition
  ref_host    TEXT,
  source      TEXT        NOT NULL,          -- direct|organic|social|referral|campaign|none
  medium      TEXT        NOT NULL,
  campaign    TEXT,
  -- client
  country     CHAR(2),                       -- null if no GeoIP
  os          TEXT        NOT NULL,
  browser     TEXT        NOT NULL,
  device      TEXT        NOT NULL,          -- desktop|mobile|tablet|other
  -- identity
  visitor     BLOB        NOT NULL,          -- 8-byte daily hash (see §6.1) — NOT the raw visitor_id
  session     BLOB        NOT NULL,          -- 8-byte session hash (see §6.2)
  -- custom
  props       TEXT,                          -- compact JSON, allowlisted keys only
  occurred_at INTEGER     NOT NULL,          -- unix micro
  received_at INTEGER     NOT NULL,
  schema_ver  INTEGER     NOT NULL DEFAULT 2,
  PRIMARY KEY (site_id, id)
);
CREATE INDEX idx_events_time   ON events (site_id, occurred_at);
CREATE INDEX idx_events_visit  ON events (site_id, visitor, occurred_at);
```

Lessons applied from v1: common query dimensions are **real columns, not JSONB** (v1's `context->>'source'` scans are unindexable); everything variable-width is capped; ints are unix-micro (portable, sorts, no tz ambiguity).

No `raw_events` audit twin — v1's replay path is replaced by: retention on `events` is configurable, and a `--retention=0` flag keeps events forever for full rebuildability. Dead events land in `dead_events` (reason, payload, first-class `kestrel replay-dead` CLI from day one).

### 5.2 `sessions` (small: ~1 row per 2–4 events)

```sql
CREATE TABLE sessions (
  site_id     BLOB NOT NULL,
  id          BLOB NOT NULL,
  visitor     BLOB NOT NULL,
  started_at  INTEGER NOT NULL,
  ended_at    INTEGER NOT NULL,
  events      INTEGER NOT NULL DEFAULT 1,
  entry_path  TEXT NOT NULL,
  exit_path   TEXT NOT NULL,
  ref_host    TEXT, source TEXT NOT NULL, medium TEXT NOT NULL, campaign TEXT,
  country CHAR(2), os TEXT, browser TEXT, device TEXT,
  is_bounce   INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (site_id, id)
);
CREATE INDEX idx_sessions_time ON sessions (site_id, started_at);
```

### 5.3 Aggregates — one table per dimension, all shapes identical

```sql
CREATE TABLE agg_site_hourly (
  site_id BLOB NOT NULL, hour INTEGER NOT NULL,      -- hour bucket, unix micro
  views INTEGER NOT NULL, events INTEGER NOT NULL,
  sessions INTEGER NOT NULL, bounces INTEGER NOT NULL,
  duration_us INTEGER NOT NULL,
  visitors_hll BLOB NOT NULL,                        -- 2^12 registers ≈ 1 KB, ±~2%
  PRIMARY KEY (site_id, hour)
);
-- identical shape: agg_pages_hourly (dim: path)
--                 agg_sources_hourly (dim: source, medium, campaign)
--                 agg_geo_hourly (dim: country)
--                 agg_devices_hourly (dim: browser, os, device)
-- and the *_daily twins for the compacted tier.
```

Why HLL for visitors: unique counts **cannot be summed** across time buckets. v1 stored scalar visitor counts per bucket (correct per-bucket, wrong when summed) and paid with a live-tail UNION to stay fresh. v2 stores a mergeable sketch per row — any range query merges sketches in microseconds, totals stay exact integers, and the dashboard never touches `events` for standard views. Error budget documented (±2%, deterministic for identical inputs). Exact per-page uniques available via `?exact=1` (falls back to `COUNT(DISTINCT)` on `events`, for drill-downs).

Storage math: hourly tier lives 48 h only. A 100-page site at 1M events/month: hourly rows ≈ 100 pages × 48 h = 4.8 k × 1 KB ≈ 5 MB; daily tier ≈ 100 × 30 × 1 KB ≈ 3 MB/month, ~36 MB/year. Negligible.

### 5.4 Auth & tenancy (kept from v1, tightened)

`users` (bcrypt 12, unique email), `sites` (UUID, soft delete, **timezone column**), `api_keys` (SHA-256 hash, `scope: ingest|read|admin`, revoked_at), `refresh_tokens` (hashed, rotating), `share_tokens` (public read-only dashboard links), `reconciliation_runs`, `dead_events`, `schema_migrations`.

JWT access 15 min / refresh 7 d with rotation (v1 design was sound — kept). First-run bootstrap: no users → dashboard shows setup screen → creates admin.

---

## 6. Write Path — the core of the design

One transaction per batch, executed by the single writer:

```
BEGIN;
 1. INSERT INTO events ... ON CONFLICT (site_id,id) DO NOTHING
    -- dedup; only actually-inserted rows flow to the next steps:
    insert new session rows / update existing (extend ended_at, exit_path,
    events+1, clear is_bounce, add duration) — session lookup is an in-writer
    10-min LRU so most sessions cost zero reads
 2. INSERT INTO sessions ... ON CONFLICT DO UPDATE
 3. For each distinct (site, hour, dim) in the batch's NEW rows:
      INSERT INTO agg_*_hourly ... ON CONFLICT DO UPDATE
        SET views = views + Δ, ..., visitors_hll = merge(visitors_hll, Δ_hll)
 4. any dead-letters → INSERT INTO dead_events
COMMIT;
```

Properties:

- **Aggregates are always consistent with events** — same transaction. No rollup lag, no work-queue table, no cron dependency for freshness (v1 needed `aggregate_work_queue` + 6 scheduled builders + 3 reconcilers; v2 replaces that entire subsystem with step 3 + the reconciler as a safety net).
- **Late events** (clock skew, server-side imports) upsert into their true hour; a day-old event still lands correctly.
- **Idempotent re-delivery** in distributed mode: dedup at step 1 makes at-least-once queues safe.
- **Bounce/duration** are resolved via the `events`/`is_bounce` counters on `sessions` — final states folded into aggregates by the session finalizer + reconciler (a session's bounce verdict is provisional until 30-min idle close).

Write amplification is bounded: within a 200 ms batch, one site's events touch few distinct (hour, path, source, …) rows — typically tens of upserts per 500 events.

Throughput budget (SQLite, WAL, balanced durability, laptop-class NVMe): target **sustained 20 k events/s** (batched insert + upserts ≈ 3–5 k rows/s × 5–10 statements… measured, not hoped — CI benchmark guards this). A solo-dev site at the 99th percentile (~50 events/s peak) has 400× headroom. Postgres mode: shard by site across writer nodes.

### 6.1 Identity — cookieless by default

```
visitor = HMAC-SHA256(server_secret, site_id | day_or_month_salt | ip | ua | lang)[:8]
```

- No cookies, no localStorage → no consent banner needed in most jurisdictions (documented, not legal advice).
- Salt rotation `daily` (default — daily visitors can't be tracked across days) or `monthly` (better retention/cohort stats). Per-site setting.
- Raw IP is **never stored**; only the truncated hash above. GeoIP resolution happens in-memory during enrichment, then the IP is dropped.
- Optional explicit visitor mode (first-party cookie) for logged-in cross-device journeys — off by default.

### 6.2 Sessionization — server-side

```
session = first 8 bytes of HMAC(server_secret, site_id | visitor | hour_bucket(visitor's first seen))
```

Extended/re-anchored by the writer using the sessions table + LRU: same visitor within 30 min of last event → same session row (ended_at extended); gap > 30 min → new session. Client-provided session hints ignored (v1 trusted the client's sessionStorage — clearing it inflated visitor counts).

---

## 7. Read Path

### 7.1 Query compiler

Dashboard metrics are declarative: `{ metric: "visitors", dimension: "path", range: "30d", interval: "day", filters: {source: "organic"} }`. A small compiler translates to SQL over the aggregate tier:

- Range fully inside the daily tier (older than 48 h): scan `agg_*_daily` rows, merge HLLs in Go for visitor counts, sum integers.
- Range touching the last 48 h: daily tier + hourly tier, merged.
- `?exact=1` or breakdowns with no aggregate (e.g., filtered custom-event props): falls back to `events` scans (indexed by site + time).
- Timezone: all storage UTC; day-bucketing applies the site's tz in Go when grouping hourly rows into days (SQLite has no tz support — doing it in the compiler keeps SQL portable).

Performance budget: **standard dashboard views p95 < 50 ms at 10 M events/month**, because they never scan `events`.

### 7.2 Endpoints

| Route | Notes |
|---|---|
| `GET /api/v1/stats/:site/overview|pages|sources|geo|devices|campaigns` | aggregate tier |
| `GET /api/v1/stats/:site/realtime` | RAM ring buffer |
| `GET /api/v1/stats/:site/events` | raw drill-down, cursor-paginated |
| `POST /api/v1/stats/:site/funnel` | v1.1 — ordered steps over `events` |
| `POST /api/v1/stats/:site/retention` | v1.1 — visitor-hash cohort recurrence |
| `GET /share/:token/*` | public read-only dashboard |
| `GET /api/v1/sites` · `POST/PATCH/DELETE` | management |
| `POST /api/v1/keys` · `GET` · `DELETE /:id` | scoped keys (ingest/read) |
| `POST /api/event` · `GET /js/script.js` | public ingest + tracker |
| `GET /healthz` `GET /readyz` `GET /metrics` | liveness / storage ping / Prometheus |

Full OpenAPI 3.1 spec in `docs/openapi.yaml` from day one — the stats API doubles as the public integration API (like Plausible's), which is a top adoption driver.

---

## 8. Storage Drivers & Scale Path

| Tier | Config | Ceiling (per node) | Notes |
|---|---|---|---|
| Embedded | default; `./data/kestrel.db` | ~50 M events retained, ~20 k events/s ingest | SQLite WAL, single writer, `modernc.org/sqlite` (pure Go, CGO-free → trivial cross-compile; CGO build tag available for max perf) |
| Distributed | `KESTREL_MODE=distributed`, Postgres + Redis Stream | ~1 B events, horizontal writers/queriers | Same binary; `kestrel server` × N behind any LB, `kestrel worker` × M, consumer groups + acks; per-site sharding |
| Columnar (future, v2.x) | read replica path | unlimited-ish | DuckDB/ClickHouse behind the same query interfaces; the aggregate tier already shields queries from raw-scan costs, so this is optional, not inevitable |

Capacity math (embedded): event row ≈ 220 B + indexes ≈ 400 B all-in → 1 M events/month ≈ 400 MB/yr with default retention (180 d ⇒ bounded ≈ 600 MB steady-state). A 5 M-events/month site fits comfortably on a 10 GB volume.

---

## 9. Security

- Rate limiting (per-key ingest, per-IP auth) — built-in, not optional.
- CORS allowlist; security headers on dashboard routes.
- API keys scoped `ingest | read | admin`; shown once; site-scoped by construction (v1's `AssertSiteScope` kept).
- HMAC option for server-side ingestion (replay windows, timestamped).
- Secrets: `JWT_SECRET` + `IDENTITY_SECRET` required at first boot, generated to a `secrets.yaml` if absent (0-config without foot-guns for single-node; env override for orchestration).
- `SECURITY.md`, `govulncheck` + `gosec` in CI, pinned action versions, no telemetry in the engine itself (check-for-updates is opt-in).
- PII posture: no raw IPs, no UA strings retained (only parsed classes), query strings stripped by default, props allowlisted per site.

## 10. Observability & Ops

- `/metrics`: Prometheus format (Go runtime, ingest rates/latencies, spool depth, batch commit times, dead-letter count, reconcile drift, storage sizes). Grafana dashboard shipped in-repo. (Replaces v1's per-process JSON counters, which broke behind the LB.)
- `slog` JSON logs, request IDs, sampling knob for ingest (log at warn/error by default — quiet by design).
- `kestrel admin` CLI: `create-user`, `reset-password`, `replay-dead`, `backfill --from --to`, `doctor` (storage check, geoip presence, clock skew).
- Config: flags > env > `kestrel.yaml` > defaults; every knob documented.
- Backups = copy the data dir / `pg_dump`; documented restore + verify runbook.

## 11. Performance Budgets & Benchmarks

| Metric | Budget | Guard |
|---|---|---|
| Ingest p99 (embedded, balanced) | < 15 ms | CI: `bench ingest` vs baselines |
| Sustained ingest (embedded) | ≥ 20 k events/s | nightly load test |
| Dashboard query p95 (30 d, 10 M ev/mo site) | < 50 ms | CI: read-under-write |
| Binary size | < 15 MB | release build check |
| Idle RSS | < 60 MB | smoke test |
| Cold start → serving | < 2 s | smoke test |

Reuse the existing `benchmarks/` harness (k6-style ingest + read-under-write) as the CI regression gate. Profile hooks (`/admin/pprof`, fgprof) always available.

## 12. Project Scaffolding (open-source readiness)

- MIT license; `CONTRIBUTING.md`, CoC, issue/PR templates, security policy.
- CI: golangci-lint, `go test ./...` (unit + testcontainers matrix for SQLite **and** Postgres — dialect drift is the #1 silent breakage risk), govulncheck, Docker build, benchmark regression job.
- Releases: semver + conventional commits, goreleaser, multi-arch images (amd64/arm64) on GHCR, changelog.
- Docs site: 5-minute quickstart, self-host guide (reverse proxy + TLS, backups, scaling to distributed mode), API reference (from OpenAPI), tracker docs, GDPR notes, migration importers (GA4/Umami/Plausible CSV — v1.1, big adoption lever).
- `scripts/download-geolite.sh` (MaxMind license key; DB never bundled) and a no-GeoIP degraded mode.
- Demo: `kestrel demo` seeds a site with generated traffic for evaluation.

## 13. Roadmap

| Cut | Contents |
|---|---|
| **v1.0 MVP** | Single binary, SQLite, tracker + dashboard embed, cookieless identity, server-side sessions, write-time aggregates + HLL, bot filter, rate limiting, auth + keys + share links, realtime, retention, Prometheus metrics, OpenAPI, CI/releases/docs |
| **v1.1** | Custom-event props queries, funnels, retention cohorts, CSV importers, npm tracker + React/Next wrappers, server-side ingestion (HMAC), `devices/campaigns` tabs |
| **v1.2** | Distributed mode GA (Postgres + Redis Streams, multi-writer), alerts/webhooks, scheduled email reports (SMTP optional), plugins (enrichment hooks) |
| **v2.x** | Columnar read tier, optional UI improvements, Go/Node/Python sender SDKs, Helm chart |

## 14. What v2 Keeps, Changes, and Drops (vs the current engine)

**Kept (proven in v1):** two-stage batching concept (now spool→batch-writer), transactional batch writes with retry classes, event dedup key, dead-lettering, scoped API keys + hashed storage, JWT/refresh design, migration runner with advisory lock, builder/reconciler discipline (as the safety-net reconciler).

**Changed:** JSONB `context` → typed columns; cron + `aggregate_work_queue` + 6 builders + 3 reconcilers → write-time aggregate upserts + one reconciler + one compactor; client session IDs → server-side sessionization; scalar visitor counts → HLL sketches; query-time UNION live-tail → aggregates always fresh; Redis mandatory → optional (distributed mode only); per-process JSON metrics → Prometheus; HAProxy-centric deploy → single binary (any LB works).

**Dropped:** `raw_events` audit twin (retention knob instead), legacy 000001 schema, hardcoded source-derivation coupling (table-driven now), mandatory GeoIP.

## 15. Risks & Mitigations

| Risk | Mitigation |
|---|---|
| HLL approximation confuses users | UI badge "±2%", `exact=1` fallback, deterministic sketches |
| SQLite write contention under burst | single-writer design + bounded spool + 503 backpressure; documented escape to Postgres mode |
| Dialect drift (SQLite/PG) | one portable SQL subset, CI matrix runs every query test on both |
| Write-time aggregation bugs double-count | dedup gate (only newly-inserted rows feed deltas) + 15-min reconciler with drift alarms |
| Session/bounce provisional states | 30-min idle finalizer; reconciler folds final verdicts |
| Pure-Go SQLite perf ceiling | CGO build tag; Postgres mode; benchmarks make the ceiling visible |
| Single-node data loss window (≤200 ms spool) | durability dial; documented; strict mode for the risk-averse |

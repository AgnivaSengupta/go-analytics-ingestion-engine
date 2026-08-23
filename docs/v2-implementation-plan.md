# v2 Implementation Plan — from current codebase to polished open-source release

> Companion to [v2-system-design.md](./v2-system-design.md) and [v2-diagrams.md](./v2-diagrams.md).
> This is a checkbox backlog: work top-to-bottom within a phase; phases are ordered so every one ships something demoable.
> Estimates assume one developer, part-time. ☑ = definition of done for the phase.

---

## Effort & outcome map

| Phase | Est. | Ships | Unlocks |
|---|---|---|---|
| 0. Safety net | 2–3 d | CI, license, tests, baseline numbers | Refactoring without fear |
| 1. Distributed ingestion | 4–6 d | Redis Streams mode, crash recovery | The resume claim, honestly |
| 2. Storage dual-mode | 4–5 d | SQLite embedded mode, `MODE` flag | Solo-dev one-binary story |
| 3. v2 write path | 7–10 d | Write-time aggregation, HLL, typed schema | Blazing-fast dashboards |
| 4. Correctness & privacy | 4–5 d | Bots, cookieless ID, server sessions | Trustworthy numbers |
| 5. Security & API | 3–4 d | Rate limits, scopes, OpenAPI, Prometheus | Safe to expose publicly |
| 6. Product polish | 5–7 d | New tracker, dashboard tabs, demo mode | Demoable product |
| 7. Launch | 3–4 d | README, docs site, releases, announcement | Open-source project |

Critical path: 0 → 1 → 2 → 3 → 4 → 5 → 6 → 7. Dashboard tasks in 6 can start in parallel with phase 3 (API shapes are stable after 3.6).

---

## Phase 0 — Safety net & repo hygiene (do this before touching anything)

**Goal: nothing gets refactored without a test catching the break, and the repo stops embarrassing itself.**

- [ ] **0.1 Add `LICENSE` (MIT).** Nothing is open source until this exists.
- [ ] **0.2 Fix `.gitignore`.** Add: `data/`, `*.exe`, `*.docx`, `.gocache/`, `bin/`. Delete `api.exe` (19 MB binary) from the working tree; verify `git status` stays clean.
- [ ] **0.3 Move design docs into `docs/`.** Root should read: readme, LICENSE, go.mod, cmd/internal/infra, dashboard, sdk.
- [ ] **0.4 GitHub Actions CI.** `.github/workflows/ci.yml`: `go vet`, `golangci-lint`, `go test ./...`, `go build ./...` on push + PR. Pin Go 1.25.
- [ ] **0.5 Unit tests for pure logic** (highest value/hour anywhere):
  - `internal/analytics`: `Normalize`, `Validate` — table-driven tests for every rejection branch (bad timestamps, relative URLs, non-`/` paths, oversized fields).
  - Worker enrichment: `deriveSource` truth table (UTM > referrer rules > direct), UA parse → os/browser/device, loopback → "Local" geo.
- [ ] **0.6 Integration tests with testcontainers** (Postgres + Redis): run migrations, push a synthetic batch through the worker pipeline, assert rows in `events`/`sessions`, a duplicate batch changes nothing. This is the test you'll lean on for phases 1–3.
- [ ] **0.7 Baseline benchmark.** Run `benchmarks/` ingest + read-under-write at 1 and 3 workers; record events/s, p99, in `benchmarks/BASELINE.md`. Every later phase compares against this.
- [ ] **0.8 Scaffolding:** `CONTRIBUTING.md`, issue templates (bug/feature), `SECURITY.md` stub.

**☑ Phase 0 done when:** CI green on a clean clone; test suite kills an injected bug in validation and in the worker write path; baseline numbers recorded.

---

## Phase 1 — Distributed ingestion core (the "distributed engine" claim becomes true)

**Goal: Redis Streams with consumer groups, acks, and crash recovery, behind a queue interface — plus the numbers that prove it scales.**

- [x] **1.1 Extract `queue.Producer` / `queue.Consumer` interfaces** in `internal/queue` from what `batcher.go` and the worker do today. The existing Redis-list implementation becomes `queue/list.go` behind the interface — behavior unchanged, tests still pass.
- [x] **1.2 Redis Streams producer** (`queue/stream.go`): `XADD` one entry per batch blob, `MAXLEN ~ 100000` approximate trim. Config: stream name, maxlen.
- [x] **1.3 Redis Streams consumer**: create consumer group (`XGROUP CREATE ... $ MKSTREAM`), `XREADGROUP COUNT 500 BLOCK 1s`, **`XACK` only after the Postgres batch transaction commits**. *(Implemented with group start `0-0` instead of `$` so pre-existing entries are never skipped, and per-entry reads so one entry = one worker transaction; see `queue/stream.go`.)*
- [x] **1.4 Crash recovery watchdog**: goroutine running `XAUTOCLAIM` every 30 s with min-idle-time 60 s — reclaims messages from dead consumers; redelivery is safe because of the `(site_id, event_id)` dedup gate. Add an integration test that kills a consumer mid-batch and asserts zero loss + zero double-count. *(Both intervals configurable via `WithClaimInterval`/`WithClaimIdleTime`; three crash-scenario integration tests cover kill-before-tx, kill-mid-tx, and kill-after-commit-before-ack.)*
- [x] **1.4c Explicit idempotency boundary** — `(site_id, event_id)` is now the named, structural idempotency contract (`analytics.Event.IdempotencyKey`): the canonical events insert is an admission gate inside the batch transaction (`ON CONFLICT DO NOTHING` + `RowsAffected()`), and every derived write — `raw_events`, `visitors`, `sessions`, `aggregate_work_queue` — is emitted only for gate-admitted events. Replaying a committed batch writes zero rows in every table; verified by integration tests across all three crash scenarios.
- [x] **1.5 Retry → dead-letter policy on the consumer**: delivery attempts tracked via stream metadata or in-process map; after N=3 failures write to `dead_letter_events` with reason, then ack (poison messages must not clog the PEL forever). *(Implemented: attempt counting uses Redis's PEL delivery counter (`XPENDING` RetryCount — survives restarts, shared across replicas); `queue.IsTransient` classifies 08xxx/40xxx/53xxx/26000/net/ctx as transient-infra → retried forever, never DLQ'd (outage backlog protection, E2E-tested); permanent failures exhaust 3 deliveries → dead-letter + ack; SQLSTATE 26000 additionally triggers a connection hijack-and-rebuild in `executeBatch` so the retry lands on a fresh session — closing the baseline's silent-loss chain.)*
- [x] **1.6 Dead-letter queue upgrade** — migration `000008`: `failure_reason`, `error_code`, `first_failed_at`/`last_failed_at`, `status` (`pending`/`replayed`), plus replay tracking (`replayed_at`, `replay_attempts`, `replay_status`). One row per identified poison event (partial unique index; repeat failures update `last_failed_at`/attempts instead of duplicating). DLQ-write → `XACK` ordering already guaranteed by `processEntry`.
- [x] **1.7 Dead-letter replay CLI**: `cmd/replay` — reads `dead_letter_events`, re-enqueues, marks replayed. (Reuses the pattern of `cmd/backfill`.) *(Core in `internal/dlq`; the worker's committing transaction marks rows `replayed` atomically via `markReplayedSQL`, so replay success is confirmed by real processing, not by the CLI. Idempotent end-to-end via the `(site_id, event_id)` gate — E2E tested, including forced duplicate enqueues.)*
- [x] **1.7 Config system**: flags > env > optional yaml. Introduce `MODE=embedded|distributed`, `QUEUE=stream|list|inprocess` (temporary escape hatches; `list` gets deleted in phase 3 cleanup). *(Implemented as `internal/config` with a KEY=VALUE env-format file instead of yaml — zero dependencies, compose `env_file`-compatible; `MODE`/`QUEUE` validated with fast-fail errors, `inprocess` reserved until Phase 2; both binaries take `-config/-mode/-queue/-dsn/-redis` flags, env fallbacks unchanged for compose.)*
- [ ] **1.8 Embedded queue impl** (`queue/inprocess.go`): bounded channel handing batches straight to a writer callback — no Redis process needed. Used later by embedded mode; ship it now behind the interface.
- [x] **1.9 Scale-out proof**: docker-compose profile `distributed`: `api` ×2, `worker` ×5 (uncomment replicas), HAProxy. Load test at 1/3/5 workers → record linear-ish scaling in `benchmarks/SCALING.md`. *(Superseded by the split benchmarks below: 1.11 queue-only and 1.12 end-to-end.)*
- [x] **1.10 Delete the 700 lines of commented-out dead code** at the top of `cmd/worker/main.go` — git remembers, the file doesn't need to. *(1431 → 732 lines.)*
- [x] **1.11 Queue-only scalability benchmark** — `cmd/benchq` isolates Redis Streams → workers → parse/validate/enrich → discard (no PostgreSQL). Results (`benchmarks/QUEUE-SCALING.md`): **>130k events/s**, flat from 1 to 10 workers, zero loss — the queue layer is two orders of magnitude away from being the bottleneck.
- [x] **1.13 PostgreSQL write-path baseline** — `benchmarks/WRITEPATH.md`: current path characterized (2,501 statements/500-event tx, ~149ms, ~3.4KB WAL/event) plus A/B/C microbenchmarks. Key falsification: multi-row `unnest` writes are 32% SLOWER than the current pgx batch; COPY wins +17%; the real bottleneck is write amplification (~3.4KB WAL/event across strategies).
- [x] **1.14 Observability** — `internal/metrics` gained a Prometheus text-format registry (counters/gauges/histograms); the worker exposes `/metrics` (`-metrics`, default `:9091`) with the full requested set: queue depth/lag/pending/oldest-pending-age, events/batches/durations/retries/DLQ, transaction duration/SQL statements/deadlocks/DB errors/WAL bytes/pool usage, redeliveries/duplicates/events-replayed.
- [x] **1.12 End-to-end scalability benchmark** — `benchmarks/e2e-scale.sh` runs k6 → API → Redis Streams → W workers → PostgreSQL for W=1..5, capturing events/s, Postgres deadlocks/WAL via `pg_stat_database`, container CPU/mem via docker stats, and worker transaction metrics per run. Purpose: locate where PostgreSQL becomes the bottleneck (not linear scaling). *(First matrix run recorded in `benchmarks/E2E-SCALING.md`.)*

**☑ Phase 1 done when:** chaos test passes (kill -9 a worker mid-batch → no loss, no dupes); scaling table shows throughput growing with workers; `dead_letter_events` can be replayed end-to-end.

---

## Phase 2 — Storage dual-mode (embedded SQLite default, Postgres for scale)

**Goal: same code, two storage tiers; `MODE=embedded` runs everything in one process with zero external dependencies.**

- [ ] **2.1 Extract a `storage.Store` interface** covering what the worker writes and the query layer reads: `AppendEvents(batch)`, `UpsertSessions`, aggregate upserts, plus the query methods currently in `internal/query`. Postgres impl moves behind it unchanged.
- [ ] **2.2 SQLite driver** via `modernc.org/sqlite` (pure Go — keeps cross-compilation and scratch containers trivial): WAL mode, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`, single writer connection + read pool.
- [ ] **2.3 Portable SQL discipline**: keep queries to the common subset; **CI matrix runs the full integration suite on both SQLite and Postgres** — dialect drift is the #1 silent killer of this design.
- [ ] **2.4 Collapse the process topology for embedded mode**: `kestrel server` binary = HTTP API + in-process batch writer (consuming `queue/inprocess`) + embedded scheduler (cron jobs run in-process, leader lock via SQLite lock). In distributed mode the same binary skips the writer and the scheduler runs under a Postgres advisory lock. Decide: evolve `cmd/api` in place vs new `cmd/kestrel` — recommend new entry point, delete old ones at phase 3 cleanup.
- [ ] **2.5 Embedded compose file**: `docker run -v kestrel:/data` one-liner works; verify < 60 MB idle RSS, < 2 s cold start (record in benchmarks).
- [ ] **2.6 First-run bootstrap**: no users exist → dashboard setup screen creates admin. CLI fallback: `kestrel admin create-user`.

**☑ Phase 2 done when:** `docker run` single container on a clean VM serves tracker + dashboard + ingest with no Redis/Postgres; the same binary with `MODE=distributed` joins the phase-1 topology.

---

## Phase 3 — v2 write path & schema (the "blazingly fast" core)

**Progress (round 1):** 3.1 ✅ (baseline frozen in benchmarks/WRITEPATH.md), 3.2 ✅ (docs/WRITE-PATH.md amplification map), 3.3 ✅ (internal/sketch HLL: 2^12×6-bit dense, ±2.16% @1M, merge/idempotency property-tested — including a caught-and-fixed FNV high-bits avalanche bug), 3.4/3.5 ✅ (migration 000009: events_v2/sessions_v2/agg2_* tier with visitors_hll, share_tokens, site settings; unpartitioned deliberately — global UNIQUE(site_id,event_id) IS the idempotency boundary; btree+BRIN both created pending the 3.5 shoot-out), 3.6/3.7 ✅ (internal/storage Writer + Postgres pipeline: COPY→gate RETURNING→in-memory reduce→sorted session upserts→advisory-locked lock/read/merge/upsert aggregates→COMMIT; worker wires via WRITER=v2), 3.9 core ✅ (replay = zero delta INCLUDING identical HLL bytes; 4 concurrent writers = exact counts, ~200 visitors, zero deadlocks). Next: 3.8 (session in-tx vs deferred benchmark), 3.10 importer, 3.11 parallel-run, 3.12+ scheduler jobs.

**Goal: typed schema, write-time aggregation with HLL sketches, and the cron/work-queue subsystem deleted. This is the biggest phase — do it in strict order.**

- [ ] **3.1 HLL sketch module** (`internal/sketch`): implement or adopt dense HLL (2^12 registers, ~1 KB), ops: `New`, `Add(hash8)`, `Merge`, `Estimate`, `MarshalBinary`/`UnmarshalBinary`. Property tests: merge associativity/commutativity, estimate error < 2.5% at 1M uniques, round-trip serialize.
- [ ] **3.2 Migration `000008` (v2 schema)** per the design doc: `events` with typed dimension columns (unix-micro timestamps), `sessions` with `events`/`is_bounce`/`entry_path`/`exit_path`, five `agg_*_hourly` + `agg_*_daily` tables with `visitors_hll BLOB`, `share_tokens`, sites gain `timezone`, `bot_filter_enabled`. Keep the v1 tables untouched during migration (parallel-run).
- [ ] **3.3 Data importer** `cmd/importv1`: streams old `events` (JSONB) → new typed rows → runs the normal write path. Optional for the world, mandatory for your own historical data.
- [ ] **3.4 Rewrite the batch transaction** (the heart of v2):
  1. dedup-insert `events` (`ON CONFLICT (site_id,id) DO NOTHING`) — collect **actually-inserted** rows only;
  2. upsert `sessions` (extend `ended_at`/`exit_path`, `events+1`, clear `is_bounce`) with an in-writer LRU so steady-state costs zero reads;
  3. group new rows by `(site, hour, dimension)` → upsert `agg_*_hourly`: integer counters `+Δ`, `visitors_hll = merge(existing, Δ-sketch)`;
  4. dead-letter rejects.
  All four steps in **one transaction**, on both SQLite and Postgres (upsert syntax via the driver layer).
- [ ] **3.5 Delete the v1 rollup machinery**: `aggregate_work_queue` table usage, the 6 builders in `internal/rollups`, 3 reconcilers, and most of `cmd/cron`. Replace with scheduler jobs: **Reconciler** (15 min, recount trailing 48 h from `events`, repair drift, log `reconciliation_runs`), **Compactor** (hourly, merge `agg_*_hourly` older than 48 h into daily, delete hourly rows), **Session finalizer** (5 min, close sessions idle > 30 min), **Retention pruner** (daily, raw events > `retention_days`, dead letters > 30 d). All idempotent (range-rebuild or upsert).
- [ ] **3.6 Rewrite `internal/query`** for the aggregate tier: merge daily+hourly sketches in Go for visitors, sum integers for totals, apply site timezone for day bucketing, `?exact=1` fallback to `COUNT(DISTINCT)` on `events`. Endpoint parity with v1 plus `devices` and `campaigns`. Keep golden-file tests comparing query output against brute-force computation over the same events.
- [ ] **3.7 Realtime engine**: in-memory per-site ring (60 × 1-min buckets: views, events, small visitor sketch, top-pages). `/api/v1/stats/:site/realtime` reads RAM only. Acceptable to reset on restart — document it.
- [ ] **3.8 Performance gate**: CI benchmark — **ingest ≥ 20 k events/s embedded**, **dashboard p95 < 50 ms** on a seeded 10 M-events/month site, read-under-write stable. Update `benchmarks/` with the seeding tool.
- [ ] **3.9 Cleanup**: drop v1 tables (`analytics_events`, `hourly_stats`…, `aggregate_work_queue`) in a final migration once the importer has run; delete `cmd/cron`’s old code paths and the `list` queue impl.

**☑ Phase 3 done when:** dashboards never scan `events` for standard views; chaos + drift tests pass; perf budgets hold in CI; v1 subsystem fully deleted.

---

## Phase 4 — Correctness & privacy (numbers people can trust)

- [ ] **4.1 Bot filtering**: embedded bot-UA pattern set (vendored, ~200 patterns) enforced at enrichment; per-site toggle; filtered events counted in metrics, never stored. Tests with real crawler UA corpus.
- [ ] **4.2 Cookieless identity**: `visitor = HMAC(IDENTITY_SECRET, site|salt|ip|ua|lang)[:8]`, salt `daily|monthly` per site. Remove tracker localStorage visitor/session IDs. Raw IP never persisted (geo resolved in-memory, then dropped).
- [ ] **4.3 Server-side sessionization**: session id derived server-side; 30-min gap → new session (writer LRU + finalizer). Stop trusting client hints.
- [ ] **4.4 Fix page metrics properly**: entry count from `entry_path` on sessions; avg time-on-page from intra-session event gaps (now derivable from the new `sessions`/aggregate columns).
- [ ] **4.5 Query-string handling**: strip URL query strings by default; per-site param allowlist (for UTM-adjacent params); PII scrubbing hook.
- [ ] **4.6 DNT support**: tracker honors `navigator.doNotTrack` + opt-out cookie when the per-site toggle is on.
- [ ] **4.7 Golden dataset test**: seed a scripted user journey (5 pages, return visit, bot hit, cleared-storage revisit) → assert exact expected dashboard numbers. This is your demo dataset generator too.

**☑ Phase 4 done when:** the golden dataset produces the expected numbers on both storage modes, and a privacy audit shows no raw IP/UA/cookie identifiers anywhere in the DB.

---

## Phase 5 — Security, API & observability hardening

- [ ] **5.1 Rate limiting middleware**: token bucket per API key on ingest (default 2 k/min), per IP on auth routes. 429 + `Retry-After`. Configurable.
- [ ] **5.2 CORS allowlist** from config (kill `*`). Security headers on dashboard routes.
- [ ] **5.3 API key scopes**: `ingest | read | admin` column + enforcement; read-scoped keys power the stats API.
- [ ] **5.4 HMAC-signed server ingestion**: `POST /api/event` accepts `Authorization: Bearer` or signed bodies (timestamp + HMAC-SHA256, 5-min replay window).
- [ ] **5.5 Share tokens**: `share_tokens` table, `GET /share/:token/*` read-only dashboard route, revoke support.
- [ ] **5.6 OpenAPI 3.1 spec** (`docs/openapi.yaml`) for the full API; CI validates spec + a smoke test hits every documented endpoint (drift impossible). Generate the public API reference page from it.
- [ ] **5.7 Prometheus `/metrics`** (Go runtime, ingest rates/latency histograms, spool depth, batch commit times, DLQ size, reconcile drift, storage size) + shipped Grafana dashboard. `slog` JSON logs with request IDs. `/healthz`, `/readyz`. Remove the old JSON `/metrics`.
- [ ] **5.8 CI security**: `govulncheck` + `gosec` jobs; fill in `SECURITY.md`; `kestrel doctor` CLI (storage check, geoip presence, clock skew, secrets sanity).

**☑ Phase 5 done when:** the engine is safe to expose on a public VM: rate-limited, scoped, observable, and the API contract is machine-enforced.

---

## Phase 6 — Product polish: tracker, dashboard, demo

- [ ] **6.1 Tracker v2** (`sdk/tracker`): rewrite — ~1 KB gzipped, zero deps, cookieless, `sendBeacon` → `keepalive` fallback, SPA History-API hook, custom events with allowlisted props, 10 s / 20-event flush, DNT. Serve from `/js/script.js`. Publish to npm with TypeScript types.
- [ ] **6.2 Embed everything**: `go:embed` the tracker and the built dashboard SPA into the binary. One artifact, no file mounts.
- [ ] **6.3 Dashboard work** (can start in parallel with phase 3 once endpoints settle): devices + campaigns tabs, realtime tab, share-link UI, per-site settings (timezone, salt rotation, bot filter, param allowlist), setup wizard on first run, ±2% badge on visitor metrics linking to an explanation.
- [ ] **6.4 Demo mode**: `kestrel demo` seeds a site with the golden-dataset generator scaled to ~30 days × 1 M events; "Try the demo" button on the login page. This is what you screen-record for the README GIF.
- [ ] **6.5 Landing assets**: 60-second demo GIF/Video for README; light/dark screenshots.

**☑ Phase 6 done when:** a stranger can `docker run`, click "Try the demo", and see a populated dashboard in under a minute — with your real tracker on a test site feeding it live.

---

## Phase 7 — Open-source launch

- [ ] **7.1 Name & brand**: pick the real name (domains, npm scope, GHCR org, logo). All identifiers updated — **must happen before 7.4**.
- [ ] **7.2 README overhaul**: badges (CI, license, release), 10-second quickstart, comparison table vs Plausible/Umami, architecture diagram (from `v2-diagrams.md`), performance numbers (from `benchmarks/`), demo GIF, "when not to use this" honesty section.
- [ ] **7.3 Docs site** (Astro/Docusaurus on GitHub Pages): quickstart, self-hosting (reverse proxy + TLS, backups, restore), configuration reference, API docs (from OpenAPI), tracker guide, GDPR notes, scaling to distributed mode, troubleshooting.
- [ ] **7.4 Release engineering**: goreleaser; multi-arch (amd64/arm64) binaries + GHCR images; semver + conventional commits + CHANGELOG; signed tags. Tag `v1.0.0`.
- [ ] **7.5 GeoIP story**: `scripts/download-geolite.sh` (license key env), degraded no-GeoIP mode documented; never bundle the DB.
- [ ] **7.6 Importers (v1.1 headline, if time allows)**: GA4/Umami/Plausible CSV import — the single biggest adoption lever.
- [ ] **7.7 Community scaffolding**: discussions enabled, feature-request template, roadmap page (this file, pruned), `CODE_OF_CONDUCT.md`.
- [ ] **7.8 Launch**: Show HN draft (title: honest, e.g. "Show HN: I built a Plausible alternative in Go that runs on a single binary"), r/selfhosted + r/golang posts, dev.to build-log article (the v1→v2 story is genuinely interesting content), Product Hunt after first feedback round.

**☑ Phase 7 done when:** the repo explains itself in 60 seconds, a stranger deploys it in 5 minutes, and the announcement is live with the demo GIF and benchmark table.

---

## Standing rules while executing

1. **Nothing merges without a test that would have caught the bug it fixes.**
2. **Every phase ends with `benchmarks/` re-run** — performance regressions are found the day they land, not at launch.
3. **Both storage modes run the full integration suite on every PR** — SQLite/Postgres drift is fatal to the dual-mode story.
4. **Delete aggressively** — commented-out code, dead tables, the `list` queue, old binaries. The repo is the product.
5. **Resume checkpoint after Phase 1**: at that point "high-throughput distributed analytics ingestion engine in Go — Redis Streams consumer groups, ack-based crash recovery, idempotent transactional writes, X k events/s across N workers" is fully true with benchmark evidence.

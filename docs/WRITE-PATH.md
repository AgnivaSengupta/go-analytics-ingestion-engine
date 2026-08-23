# V1 Write-Amplification Map (Plan 3.2)

Every database operation caused by ONE ingested event through the current
v1 writer (`cmd/worker.executeBatch`), with locks and WAL consequences.
This map is the target list for the V2 rewrite: the goal is to eliminate
per-event derived writes, not to re-skin their SQL.

| # | Operation | Table(s) | Indexes touched | Locks acquired | Class |
|---|---|---|---|---|---|
| 1 | Canonical insert (idempotency gate) | `events` | PK btree, UNIQUE(site_id,event_id), idx(site,occurred_at), idx(site,session), idx(site,visitor) — 5 btrees | Row insert lock on new key | **Source of truth** |
| 2 | Raw payload insert | `raw_events` | PK, idx(site,received_at), idx(event_id) — 3 btrees | Row insert | Duplicate of #1 (payload shadow) — **removable**: fold into #1 |
| 3 | Visitor upsert | `visitors` | PK, UNIQUE(site,visitor), idx(site,last_seen) | **Row lock on hot visitor row** (UPDATE path) | Derived — replaceable by aggregate/HLL |
| 4 | Session upsert | `sessions` | PK, UNIQUE(site,session), idx(site,started_at), idx(site,visitor,started_at) | **Row lock on hot session row** (UPDATE path) | Derived — keep mutated facts, move rollups out |
| 5 | Aggregate-work insert | `aggregate_work_queue` | PK, UNIQUE(site,event), status idx | Row insert | Pure orchestration — **deleted** by write-time aggregation |
| 6 | (Cron) aggregate_work_queue claim + 6 builders re-read every event | `agg_site_hourly`, `agg_site_daily`, `agg_page_daily`, `agg_source_daily`, `agg_device_daily`, `agg_geo_daily` | per-table PKs | Range locks during rebuild windows | Derived — replaced by batch deltas at write time |
| 7 | (Cron) reconcilers ×3 recount | events/sessions/visitors | full scans of trailing window | read locks | Safety net — reduced to one reconciler |

## Per-event ledger (what one pageview costs today)

- **5 INSERT/UPSERT statements**, ~2,501 per 500-event batch
- **~12 btree index maintenance operations** (5 on `events` alone)
- **2 hot-row UPDATE locks** (visitor + session) — the measured deadlock
  source: two workers locking the same two rows in opposite arrival order
- **~3.2–3.4 KB of WAL** per event, uniformly across write strategies
  (WRITEPATH.md) — dominated by index pages and the five-table fan-out,
  which is why COPY/unnest barely moved it
- Plus deferred cron cost: every event is re-READ by rollup builders and
  the work queue is re-written, then deleted

## V2 target ledger (what one pageview should cost)

| V1 | V2 |
|---|---|
| 5 statements/event | 1 bulk COPY'd raw fact (append-only `events_v2`) |
| visitor row UPDATE | nothing per event — visitor identity lands in an HLL sketch in the batch's aggregate delta |
| session row UPDATE | 1 mutation per event into `sessions_v2` (narrow, sorted, lock-ordered), or deferred entirely (3.8 decides) |
| work_queue row + 6 cron re-reads | ~tens of aggregate UPSERTs **per batch** (Δ counters + HLL merge), never per event |
| 5 btrees on the fact table | 1 UNIQUE(site,event) + 1 time index (BRIN-vs-btree decided by 3.5 benchmark) |
| dedup gate separate from payload | gate IS the fact insert (RETURNING admitted rows) |

Classification summary: source-of-truth = the event fact (keep, append);
derived = visitor rollup, aggregate work queue, six cron builders
(eliminate or batch); defensible = session mutations (narrow + lock-ordered
until 3.8's benchmark decides in-tx vs deferred).

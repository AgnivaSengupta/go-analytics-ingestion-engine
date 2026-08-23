# Benchmark Baseline

Recorded 2026-08-22, before any v2 refactoring (see `docs/v2-implementation-plan.md`,
Phase 0.7). Every later phase compares against this page.

## Environment

- Device: 12th Gen Intel Core i5-12500H (16 threads)
- OS: Windows 11, Go 1.25.0, k6 v1.6.1, Docker Desktop (Linux engine)
- Stack: `benchmarks/docker-compose.bench.yml` (project `bench`): redis:alpine,
  postgres:16-alpine, api ×1 behind haproxy:2.9, worker ×1–3, cron

## Compute-phase micro-benchmarks (no I/O)

The worker's per-event work before any database access:
parse → normalize → validate → enrich (UA parse, source derivation; GeoIP nil).

Command:

```
go test ./cmd/worker/... -run "^$" -bench BenchmarkCompute -benchmem -benchtime=2s
```

| Benchmark | ns/op | B/op | allocs/op | Events/s/core |
|---|---:|---:|---:|---:|
| BenchmarkComputeParseMessage | 4,602 | 760 | 18 | ~217,000 |
| BenchmarkComputeValidateEvent | 1,458 | 904 | 5 | ~686,000 |
| BenchmarkComputeEnrichEvent | 3,196 | 1,584 | 24 | ~313,000 |
| BenchmarkComputeFullPipeline | 11,561 | 4,224 | 54 | ~86,500 |

**Reading:** the compute phase can sustain ~86k events/s on one core; the
pipeline is bounded by database writes and queue mechanics, not CPU.

## Full-stack ingestion benchmark (k6, steady scenario)

Scenario: ramp to 300 req/s over 1 min, hold 10 min, release; batch size 10
events/request. Reproduce with:

```
docker compose -f benchmarks/docker-compose.bench.yml -p bench --env-file .env up --build -d
eval "$(./benchmarks/seed-benchmark-site.sh)"
k6 run -e BASE_URL=http://localhost:8081 -e API_KEY=$API_KEY -e SITE_ID=$SITE_ID \
       -e SCENARIO=steady -e BENCHMARK_NAME=<name> benchmarks/ingest.js
docker compose -f benchmarks/docker-compose.bench.yml -p bench down -v
```

### Results

| Metric | 1 worker | 3 workers |
|---|---:|---:|
| Ingest throughput (requests/s) | 283.2 | 282.8 |
| Ingest throughput (events/s) | 2,832 | 2,828 |
| HTTP error rate | 0% | 0% |
| API latency p95 (ack path) | 4.3 ms | 3.5 ms |
| Events in Postgres at run end | ~1.32 M* | 306,285 |
| Redis queue backlog at run end | 918,826 | 1,349,412 |
| Worker write rate (queue-drain measurement) | **591 eps** | degraded, see below |
| Dead letters | 0 | 0 |
| **Events silently lost** | 0 observed | **~296,000 (≈15%)** |

\* includes post-run drain before measurement; the 1-worker run's queue was
still draining when the 3-worker run reset the tables.

### Findings

1. **The API tier is fast and elastic.** 2.8k events/s sustained, sub-5 ms p95,
   zero errors, zero backpressure rejections (buffer never filled). The async
   buffer→Redis design does its job at the front door.
2. **A single worker tops out near ~591 events/s.** Ingest (2.8k eps) outruns
   one worker ~5×; the Redis queue absorbs the difference and drains slowly
   (~20 min for a 700k backlog). Sustained traffic above ~600 eps per worker
   means unbounded queue growth.
3. **Scaling workers to 3 makes things WORSE and loses data.** Two compounding
   failures appear under concurrency (worker logs, `docker logs bench-worker-N`):
   - `deadlock detected (SQLSTATE 40P01)` — concurrent multi-thousand-statement
     transactions over shared tables collide;
   - `prepared statement "stmtcache_…" does not exist (SQLSTATE 26000)` — after
     a failed transaction the pgx statement cache is stale; class 26 is not in
     `isRetryable` (08\*/40\*/53\*), so the batch permanently fails after retries.
   Because `BLPOP` already consumed those messages and batch-level failures are
   neither re-queued nor dead-lettered, those events are **silently dropped**:
   1.95 M ingested − 306 k stored − 1.35 M still queued ≈ 296 k lost (~15%).

### Implications (mapped to the v2 plan)

- Phase 1 (Redis Streams + `XACK` after commit + consumer groups) fixes the
  loss: a failed batch stays pending and is reclaimed (`XAUTOCLAIM`) instead of
  vanishing; 26000 must also be treated as retryable-with-connection-rebuild.
- Phase 1 should cap the worker's in-flight transaction size (500 *messages* ×
  ~290 events ≈ 145 k statements per transaction is far too large a lock
  footprint) and shrink batch timeouts.
- Phase 3's commutative write-time aggregation removes the multi-writer
  deadlock surface entirely.
- The "scales linearly with workers" property must be **measured**, not
  assumed — this baseline is the counterexample that proves it.

## Historical results

`benchmarks/results/` also contains pre-v1-API runs from 2026-03 (legacy
`/api/ingest` schema); they are not comparable to the numbers above.

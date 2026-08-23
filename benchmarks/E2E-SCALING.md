# End-to-End Scalability Benchmark (Plan 1.12)

```
k6 → API (HAProxy) → Redis Streams → W workers → PostgreSQL
```

Harness: `benchmarks/e2e-scale.sh` — the short `scale` k6 scenario (1m ramp
to 300 req/s, 3m hold, 30s release; batch 10 → ~2.6k events/s offered),
hard reset between runs (tables truncated, stream+group deleted, workers
force-recreated at the target count). Captures k6 throughput/latency,
`pg_stat_database` deadlocks + WAL deltas, `docker stats` CPU/memory, and
per-worker Prometheus metrics (transaction duration, SQL statements,
retries, deadlocks, DB errors) from the new worker `/metrics` endpoint.

Environment: same as BASELINE.md (Docker Desktop/WSL2, i5-12500H), Postgres
16-alpine, `QUEUE=stream`, ~700k events per run.

## Results

| Workers | Ingest eps¹ | API p95 | Events stored | Loss | Deadlocks (PG)² | Retries (w1) | DB errors | DLQ | Avg tx ms (w1) |
|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| 1 | 2,601 | 4.3 ms | 702,860 | **0** | 0 | 0 | 0 | 0 | 137.9 |
| 2 | 2,611 | 3.9 ms | 704,990 | **0** | 0 | 0 | 0 | 0 | 187.6 |
| 3 | 2,570 | 7.6 ms | 695,570 | **0** | 5 | 2 | 0 | 0 | 264.7 |
| 4 | 2,580 | 9.4 ms | 696,590 | **0** | 11 | 3 | 1 | 0 | 226.4 |
| 5 | 2,575 | 14.1 ms | 703,520 | **0** | 13 | 4 | 0 | 0 | 452.1 |

¹ The scenario offers a fixed ~2.6k events/s, so ingest throughput is flat
  by design; the measured quantities are losslessness and contention cost.
² Cumulative `pg_stat_database.deadlocks` delta per run (all workers).

Resources at 5 workers: Postgres ~100% of one core / 1.15 GiB, Redis 0.4% /
312 MiB, each worker ~8.5 MiB RSS. WAL ≈ 2.2 GB per ~700k-event run =
**~3.2 KB/event**, confirming WRITEPATH.md.

## Findings

1. **Lossless at every worker count.** v1 lost ~15% of events at 3 workers
   (BASELINE.md); the stream transport stores every offered event at 1–5
   workers with zero DLQ writes. The resume claim now has its measured
   counterexample-proof.
2. **PostgreSQL is the bottleneck, and it announces itself as lock
   contention.** Deadlocks appear at ≥3 concurrent writers (5→13 per run),
   worker transaction latency inflates 138 ms → 452 ms, and Postgres pins
   ~one core at the offered load. Throughput does not degrade because the
   offer is fixed — but the contention trend is unambiguous.
3. **The reliability stack absorbs the contention.** Deadlocks are retried
   (40P01 → transient → retry); at 4 workers one batch exhausted its
   in-process retries (`db_errors=1`), stayed unacked, was redelivered by
   the watchdog, and committed on redelivery — the failure path the crash
   tests simulate, caught happening organically with zero operator
   involvement and zero loss.
4. **Redis and the workers are nowhere near their limits** (0.4% CPU /
   8 MB RSS), consistent with QUEUE-SCALING.md's >130k events/s
   queue-layer ceiling. All Phase-2/3 optimization work belongs on the
   write path: shrink the per-event write set (~3.2 KB WAL/event, five
   tables) and make concurrent writes commutative (Phase 3's aggregate
   upserts) instead of lock-ordering-dependent.

Not linear scaling — as specified, this benchmark's purpose was to locate
the wall, and it is PostgreSQL row-lock contention plus write
amplification, not the queue, not the API, not Redis.

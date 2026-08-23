# Queue-Only Scalability Benchmark (Plan 1.11)

Measures the distributed ingestion layer in isolation — **no PostgreSQL**:

```
Redis Streams → N workers → parse / validate / enrich → discard
```

Tool: `cmd/benchq` (real `StreamQueue` consumers with live watchdogs,
one `XREADGROUP COUNT 1 BLOCK 1s` per entry, full compute pipeline via
`internal/enrich`).

```
go run ./cmd/benchq -redis redis://localhost:6381 -workers N -producers P -duration 10s
```

Environment: Redis 7-alpine (Docker Desktop, WSL2), i5-12500H,
500-event entries, 10s runs, zero residual lag/pending in every run.

## Results

Single producer (producer-bound):

| Workers | events/s | per worker | avg entry latency | Redis ping p50/p95 |
|---:|---:|---:|---:|---|
| 1 | 27,900 | 27,900 | 5.8 ms | 0.64 / 1.6 ms |
| 3 | 29,950 | 9,983 | 5.4 ms | 0.64 / 1.5 ms |
| 5 | 27,250 | 5,450 | 5.6 ms | 0.66 / 1.5 ms |
| 10 | 30,750 | 3,075 | 5.5 ms | 0.80 / 3.0 ms |

Four producers (finding the consumer ceiling):

| Workers | events/s | residual lag/pending |
|---:|---:|---|
| 1 | 142,550 | 0 / 0 |
| 3 | 136,450 | 0 / 0 |
| 5 | 130,300 | 0 / 0 |
| 10 | 136,400 | 0 / 0 |

## Answers

1. **How fast can the distributed ingestion/consumer layer process events?**
   **>130k events/s** on laptop-class hardware, losslessly (produced =
   processed, zero residual pending in every run). With a single producer
   the stack sustains ~28–31k events/s; the flat 1→10 worker curve shows
   consumers are never the constraint — throughput is bounded by producer
   XADD rate and Redis's single-threaded processing, not by workers.
2. **Scaling is contention-free.** 10 workers share the group with no
   throughput degradation and no loss — the opposite of the v1 list
   transport whose 3-worker run lost 15% of events (BASELINE.md). The
   batch-per-entry design (one XREADGROUP round-trip per 500 events,
   acked after processing) is why: the v1 worker paid one BLPOP round-trip
   per event (~600 eps ceiling); the stream worker pays one per batch.
3. **The queue layer is no longer the bottleneck — by two orders of
   magnitude.** Queue/consumer ceiling >130k events/s vs the PostgreSQL
   write path's ~3.4k events/s (WRITEPATH.md). Phase 1's remaining
   scaling work is entirely database-side, which is precisely Phase 2/3's
   agenda.

Caveats: consumers run as goroutines in one process (Redis RTTs dominate,
so the throughput conclusion transfers; process-level CPU overhead would
shave the absolute numbers). Redis CPU/memory sampled externally via
`docker stats` during runs; the ping histogram above is the in-process
latency view.

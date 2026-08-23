# PostgreSQL Write-Path Baseline (Plan 1.13 / 3.1 — FROZEN)

> **Immutable V1 comparison point.** Every V2 write-path optimization is
> measured against this table. Do not re-run into this file; append new
> rounds in separate sections or files.

Measured 2026-08-23 against the full current schema (migrations 000001–000008),
identical rows, hardware, and durability settings for all three strategies.

## Current implementation, characterized

One 500-event worker batch = **2,501 SQL statements** in one transaction
(idempotency gate 500 + derive 4×500 + mark-replayed 1), executed via pgx
`SendBatch` pipelining on a dedicated pooled connection.

| Metric | Value |
|---|---:|
| Transaction duration (500 events) | ~149 ms |
| Throughput | ~3,354 events/s |
| WAL generated | ~1.75 MB per batch (**~3.4 KB per event**) |

## System-level measurements (from E2E-SCALING.md, same round)

| Signal | V1 measured value |
|---|---|
| Single-writer events/s ceiling | ~3,354 (write-path) / 2,601 sustained E2E |
| Multi-worker deadlocks | 5→13 per run at 3–5 workers (row-lock ordering) |
| Worker transaction latency | 138 ms (1 worker) → 452 ms (5 workers) |
| Postgres CPU | ~100% of one core at 2.6k events/s |
| WAL rate at 2.6k events/s | ~8.3 MB/s (~3.2 KB/event, all strategies) |
| Postgres memory | ~1.1 GiB RSS (default config) |
| Connection pool usage | 1 acquired conn per worker (single-writer design) |
| DB errors reaching redelivery | 1 per ~700k events at 4 workers (recovered, zero loss) |

## Isolated microbenchmarks (A/B/C)

`go test ./cmd/worker/ -run '^$' -bench BenchmarkWritePath -benchtime 10x -count 3`
against Postgres 16-alpine (Docker Desktop, Windows/WSL2, NVMe). Medians of 3:

| Strategy | Statements/batch | events/s | ms/batch | WAL MB/batch |
|---|---:|---:|---:|---:|
| A. Current row-by-row (pgx batch) | 2,501 | **3,354** | 149 | 1.75 |
| B. Multi-row `unnest()` writes | 6 | **2,269** | 220 | 1.73 |
| C. COPY → staging → INSERT..SELECT | ~7 | **3,915** | 128 | 1.72 |

## Findings

1. **The "obvious" rewrite is a regression.** Strategy B (six parallel-array
   `unnest` statements) is **32% slower** than the current per-event pgx
   batch. pgx's batch pipelining already amortizes network round-trips, so
   multi-row INSERTs save nothing on transport and instead pay for encoding
   16 parallel text/timestamptz/jsonb arrays plus server-side row production
   from the unnest scans. Assumption falsified — do not "optimize" by
   merging statements without measuring.
2. **COPY wins, modestly.** +17% over current (3,915 vs 3,354 events/s),
   ~15% lower latency. Worth having, not transformative.
3. **The real bottleneck is write amplification, not statement shape.** WAL
   is ~3.4 KB per event across all three strategies — five tables plus
   their indexes per event. At the v2 target of 20k events/s that implies
   ~70 MB/s of WAL just for ingestion. Phase 3's write-time aggregation
   (gate + aggregates in one step, raw payload optional) is what attacks
   this number; A/B/C all sit on the same floor.
4. **Single-writer ceiling ~3.3–3.9k events/s** on this hardware. The v2
   20k events/s single-node budget needs either Phase 3's reduced write set
   or the distributed mode's N writers.

## Implications for Phase 3

- Keep the gate-then-derive transaction shape; adopt COPY staging for the
  raw-payload table if it stays large.
- Priority order for the write path: (1) shrink the per-event write set
  (aggregates instead of per-event rollup rows), (2) COPY for bulk tables,
  (3) revisit durability settings (group commit) — statement merging is
  explicitly deprioritized by this data.

Environment: 12th Gen i5-12500H, Postgres 16-alpine in Docker Desktop
(WSL2), `synchronous_commit=on` (default). Absolute numbers are
environment-specific; the A/B/C *ranking* and the WAL-per-event figure are
the transferable results.

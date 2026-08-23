# Testing & Benchmark Architecture

The test suite is structured into three distinct tiers:

```
┌─────────────────────────────────────────────────────────────────┐
│ Tier 1: In-Memory Unit Tests (Fast, zero dependencies)          │
│         - Package unit tests (*_test.go)                        │
│         - Mock Redis stream & error classification              │
│         - HyperLogLog union/merge & LRU cache tests             │
├─────────────────────────────────────────────────────────────────┤
│ Tier 2: Database & Stream Integration Tests (Docker required)   │
│         - Storage engine & PostgreSQL advisory lock tests       │
│         - Redis Streams consumer & XAUTOCLAIM crash recovery   │
│         - Delivery policy & commit-before-ack verification      │
├─────────────────────────────────────────────────────────────────┤
│ Tier 3: End-to-End System & Saturation Benchmarks (k6 + Docker) │
│         - Full E2E scaling (1w, 3w, 5w workers)                 │
│         - Live distributed worker crash injection               │
│         - Historical V1 vs V2 analytics parity verification     │
│         - Saturation curve analysis (2K → 20K EPS)              │
└─────────────────────────────────────────────────────────────────┘
```

---

## 1. Quick Start with Unified Test Runner

Use the unified test runner [`scripts/test.ps1`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/scripts/test.ps1):

```powershell
# Run Tier 1 Unit Tests (Instant, in-memory)
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier unit

# Run Tier 2 Integration Tests (Requires Postgres/Redis)
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier integration

# Run Tier 3 Historical Analytics Parity Validation
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier parity

# Run Tier 3 Full E2E Worker Scaling & Crash Redelivery Suite
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier e2e

# Run Tier 3 Saturation Curve Benchmark (2K -> 20K EPS)
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier saturation

# Run All Tiers Sequentially
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier all
```

---

## 2. Directory Layout & Test Mapping

### Tier 1: Unit Tests
* [`internal/sketch/sketch_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/internal/sketch/sketch_test.go) — HyperLogLog serialization, cardinality bounds, commutative/associative union merges.
* [`internal/storage/lru_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/internal/storage/lru_test.go) — In-memory session LRU cache, TTL expiry, delta flushing.
* [`internal/queue/stream_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/internal/queue/stream_test.go) — Mock Redis Streams, consumer groups, retry backoff, entry decoding.
* [`internal/queue/errorclass_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/internal/queue/errorclass_test.go) — Transient vs permanent SQLSTATE error classification.
* [`internal/queue/batcher_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/internal/queue/batcher_test.go) — Micro-batching queues and timeouts.
* [`internal/query/query_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/internal/query/query_test.go) — Time-window alignment and range derivation helpers.
* [`cmd/api/main_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/cmd/api/main_test.go) — HTTP handler admission, normalization, and API key validation.
* [`cmd/cron/main_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/cmd/cron/main_test.go) — Background maintenance job intervals and scheduler logic.
* [`cmd/worker/enrichment_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/cmd/worker/enrichment_test.go) — IP address and User-Agent parser tests.

### Tier 2: Package Integration Tests
* [`internal/storage/postgres_integration_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/internal/storage/postgres_integration_test.go) — Idempotent COPY batch staging, advisory locking, multi-hour batch spanning day boundaries.
* [`cmd/worker/stream_integration_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/cmd/worker/stream_integration_test.go) — Live Redis Stream reading, consumer group consumer dispatch.
* [`cmd/worker/recovery_integration_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/cmd/worker/recovery_integration_test.go) — `XAUTOCLAIM` watchdog recovery for abandoned pending entries.
* [`cmd/worker/delivery_policy_integration_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/cmd/worker/delivery_policy_integration_test.go) — Commit-before-ack ordering and DLQ routing.
* [`cmd/worker/pipeline_integration_test.go`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/cmd/worker/pipeline_integration_test.go) — Full worker event ingest-to-database integration.

### Tier 3: End-to-End & Load Benchmarks (`benchmarks/`)
* [`benchmarks/run-v2-full-eval.ps1`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/benchmarks/run-v2-full-eval.ps1) — Complete E2E evaluation (1w/3w/5w scaling, mid-stream `SIGKILL` crash recovery, idempotent migration).
* [`benchmarks/run-saturation-curve.ps1`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/benchmarks/run-saturation-curve.ps1) — Step-by-step saturation curve analysis (2K → 20K EPS) with continuous 400ms CPU & queue sampling.
* [`benchmarks/run-ceiling-benchmark.ps1`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/benchmarks/run-ceiling-benchmark.ps1) — High-volume 2.18M event ceiling stress test.
* [`benchmarks/test-analytics-parity.ps1`](file:///c:/Users/AGNIVA%20SENGUPTA/Desktop/analytics/analytics-engine/benchmarks/test-analytics-parity.ps1) — Numerical validation comparing legacy V1 query calculations with V2 `agg2_*` tables.

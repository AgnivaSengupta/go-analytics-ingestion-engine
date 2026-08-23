# Analytics Engine

High-throughput, real-time analytics ingestion and aggregation engine built with Go, Redis Streams, and PostgreSQL 16.

Designed for high write efficiency with **dual-grain write-time aggregation, HyperLogLog distinct visitor sketches, zero-loss crash recovery, and transaction advisory locking**.

---

## System Architecture

### 1. Write Path (Ingestion & Processing)

```mermaid
flowchart TD
    subgraph Ingestion ["Ingestion Layer (HTTP / Edge)"]
        Client["HTTP Clients / Trackers"] -->|POST /v1/ingest| HAProxy["HAProxy Load Balancer (:8080)"]
        HAProxy --> API1["API Node 1 (Fiber)"]
        HAProxy --> API2["API Node 2 (Fiber)"]
        API1 --> Batcher1["In-Memory Batcher (100ms / 500 evts)"]
        API2 --> Batcher2["In-Memory Batcher (100ms / 500 evts)"]
    end

    subgraph Transport ["Durable Transport Layer"]
        Batcher1 -->|XADD| Stream["Redis Streams (analytics_stream)"]
        Batcher2 -->|XADD| Stream
        Watchdog["Watchdog (XAUTOCLAIM)"] -.->|Reclaim abandoned entries| Stream
    end

    subgraph Processing ["Worker Pool (WRITER=v2)"]
        Stream -->|XREADGROUP| W1["Worker 1"]
        Stream -->|XREADGROUP| W2["Worker 2"]
        Stream -->|XREADGROUP| WN["Worker N"]
        
        W1 --> Stage["1. COPY to staging_events"]
        Stage --> Gate["2. Idempotent Gate Dedup (site_id, event_id)"]
        Gate --> Reducer["3. In-Memory Delta & HLL Reduction (Hour & Day)"]
        Reducer --> Tx["4. Atomic Transaction + Advisory Lock"]
    end

    subgraph Storage ["PostgreSQL 16 Storage Engine"]
        Tx --> FactTable[("events_v2 (Raw Facts)")]
        Tx --> SessionsTable[("sessions_v2 (Sessions)")]
        Tx --> HourlyAgg[("agg2_*_hourly (48h TTL)")]
        Tx --> DailyAgg[("agg2_*_daily (Permanent)")]
        Tx --> DLQ[("dead_letter_events (Failed)")]
        Tx -->|COMMIT| PostCommit["5. XACK to Redis Stream"]
    end

    subgraph Maintenance ["Background Scheduler (cmd/cron)"]
        CronFinalize["Session Finalizer (every 5m)"] --> SessionsTable
        CronCompact["Hourly TTL Pruner (every 1h)"] --> HourlyAgg
        CronReconcile["Trailing Reconciler (every 15m)"] --> FactTable
        CronReconcile -.-> DailyAgg
    end

    classDef primary fill:#2563eb,stroke:#1d4ed8,stroke-width:2px,color:#fff;
    classDef storage fill:#059669,stroke:#047857,stroke-width:2px,color:#fff;
    classDef queue fill:#d97706,stroke:#b45309,stroke-width:2px,color:#fff;
    classDef bg fill:#475569,stroke:#334155,stroke-width:1px,color:#fff;

    class Client,HAProxy,API1,API2 primary;
    class Stream,Watchdog queue;
    class FactTable,SessionsTable,HourlyAgg,DailyAgg,DLQ storage;
    class CronFinalize,CronCompact,CronReconcile bg;
```

### 2. Read Path (Query & Analytics)

```mermaid
flowchart TD
    subgraph QueryEngine ["Query API & Dashboard"]
        Dashboard["Web Dashboard / API Clients"] -->|GET /v1/sites/:site_id/*| QueryAPI["Query Engine (:8080)"]
    end

    subgraph Storage ["PostgreSQL 16 Storage Engine"]
        FactTable[("events_v2 (Realtime Window)")]
        DailyAgg[("agg2_*_daily (Historical Data)")]
    end
    
    subgraph Aggregation ["In-Memory Resolution"]
        QueryAPI -->|Index Scan 0.19ms| FactTable
        QueryAPI -->|Pre-aggregated Daily| DailyAgg
        FactTable -.-> MergeHLL["In-Go HLL Sketch Union Merge"]
        DailyAgg -.-> MergeHLL
        MergeHLL --> Response["JSON Analytics Response"]
    end

    classDef primary fill:#2563eb,stroke:#1d4ed8,stroke-width:2px,color:#fff;
    classDef storage fill:#059669,stroke:#047857,stroke-width:2px,color:#fff;
    classDef bg fill:#475569,stroke:#334155,stroke-width:1px,color:#fff;

    class Dashboard,QueryAPI primary;
    class FactTable,DailyAgg storage;
    class MergeHLL bg;
```

---

## Core Technical Invariants

1. **Write-Time Dual-Grain Ingestion**:
   Every admitted batch updates both `agg2_*_hourly` (48-hour trailing) and `agg2_*_daily` (permanent history) inside the ingestion transaction. The daily tier is continuously up to date in real time.
2. **HyperLogLog Distinct Counts**:
   Unique visitors across arbitrary multi-day date ranges are computed with mathematical precision using 14-bit HyperLogLog sketches ($m=16,384$, standard error $\approx 0.81\%$). Sketches are stored in PostgreSQL and merged via union in Go during read queries.
3. **Idempotency & Zero Loss**:
   Events are deduplicated on `(site_id, event_id)` at the storage gate. Workers acknowledge Redis Stream messages (`XACK`) **only after** the database transaction commits. If a worker crashes mid-batch, `XAUTOCLAIM` redelivers the unacknowledged entry to a peer worker with zero duplicates or data loss.
4. **75% Lower Write Amplification**:
   Pre-reducing deltas in memory and replacing row-by-row queries with `COPY` staging reduced transaction overhead from 2,501 queries per batch to a single batch write, lowering WAL generation from **~3.3 KB to ~0.82 KB per event**.

---

## Services

| Binary | Description |
|---|---|
| `api` | High-throughput HTTP ingestion and query service. Micro-batches incoming payloads to Redis Streams and serves dashboard queries. |
| `worker` | Stream consumer pool. Validates, enriches, deduplicates, and aggregates events directly to PostgreSQL 16. |
| `cron` | Background maintenance daemon. Manages session finalization (5m), hourly TTL cleanup (1h), trailing reconciliation (15m), and retention pruning. |
| `migrate` | Database migration runner applying versioned SQL schemas from `infra/migrations/`. |
| `importv1` | High-speed historical data migration CLI migrating legacy V1 JSONB events into typed V2 storage. |

---

## Project Structure

```text
cmd/
  api/          - Ingestion and Query HTTP server (Fiber)
  worker/       - Redis Streams consumer worker pool
  cron/         - Background maintenance scheduler
  migrate/      - SQL migration executor
  importv1/     - Historical V1-to-V2 data migration tool

internal/
  analytics/    - Canonical event schemas, validation, and normalization
  auth/         - Public API key authentication & JWT authorization
  config/       - Environment configuration and defaults
  metrics/      - Prometheus metrics registry and transaction telemetry
  query/        - Query API engine with in-Go HyperLogLog sketch merging
  queue/        - Redis Streams client, micro-batcher, and XAUTOCLAIM watchdog
  sketch/       - 14-bit HyperLogLog implementation and union merges
  storage/      - V2 typed storage engine, COPY staging, LRU cache & advisory locks

infra/
  migrations/   - Versioned SQL migrations (000001 through 000009)
  haproxy/      - HAProxy configuration for API load balancing

tests/
  e2e/          - Full E2E worker scaling, crash redelivery, and parity test harnesses
  k6/           - k6 load generation scenarios (smoke, steady, step, spike, saturation)

benchmarks/
  E2E-SCALING.md - End-to-end benchmark results, saturation curves, and performance analysis
```

---

## Benchmark Highlights (V1 vs V2)

| Metric / Dimension | V1 Baseline | V2 Architecture | Result / Improvement |
|:---|---:|---:|:---|
| **Single-Worker Measured Throughput** | ~591 eps | **~9,097 eps** | **15.4× increase** (1,439% throughput gain) |
| **Concurrency Scaling (3–5 workers)** | Deadlock cascade / loss | **8,400 – 8,700 eps** | **Stable** (0 deadlocks observed) |
| **Event Loss Rate** | ~15% in failure run | **0.00% observed** | **Lossless across all tested runs** |
| **WAL Rate per Event** | ~3.2 – 3.4 KB | **~0.81 – 0.82 KB** | **~75% lower write amplification** |
| **API Ingestion p95 Latency** | 4.3 ms → 14.1 ms | **2.74 ms → 2.83 ms** | **Flat sub-3ms latency under load** |
| **Realtime Query Duration** | Table scan | **0.19 ms (Index Scan)** | **Sub-millisecond on benchmark dataset** |
| **Sustainable Write Ceiling** | ~591 eps | **~13,000 – 15,000 eps** | **PostgreSQL CPU saturation ceiling** |

*See [`benchmarks/E2E-SCALING.md`](benchmarks/E2E-SCALING.md) for full benchmark methodology, saturation curves, and analysis.*

---

## Getting Started

### 1. Local Setup

Copy the environment file:

```bash
cp .env.example .env
```

Start the entire system with Docker Compose:

```bash
docker compose up --build
```

### 2. Running Tests

The test suite is structured into 3 distinct tiers:

```powershell
# Tier 1: In-memory Unit Tests (Fast, zero dependencies)
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier unit

# Tier 2: Database & Redis Integration Tests
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier integration

# Tier 3: Historical Analytics Parity Validation
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier parity

# Tier 3: Full E2E Worker Scaling & Crash Redelivery Suite
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier e2e

# Tier 3: Saturation Curve Benchmark (2K -> 20K EPS)
powershell -ExecutionPolicy Bypass -File .\scripts\test.ps1 -Tier saturation
```

---

## API Reference

The API runs on port `8080` (or `:8081` when using HAProxy).

### Ingest Endpoints (Requires `Authorization: Bearer <PUBLIC_API_KEY>`)

* `POST /v1/ingest` — Batch event ingest (JSON array of events)
* `POST /v1/events` — Single event ingest

### Query Endpoints (Requires `Authorization: Bearer <JWT_TOKEN>`)

* `GET /v1/sites/:site_id/overview` — Top-line metrics and time series
* `GET /v1/sites/:site_id/realtime` — Real-time activity (trailing 30 minutes)
* `GET /v1/sites/:site_id/pages` — Top page path performance
* `GET /v1/sites/:site_id/sources` — Traffic referrer breakdown
* `GET /v1/sites/:site_id/countries` — Geographic traffic breakdown

### Operational Endpoints

* `GET /health` — Service health and Redis connectivity
* `GET /metrics` — Prometheus metrics registry

# Analytics Engine v2 — System Diagrams

> Mermaid companion to [v2-system-design.md](./v2-system-design.md).
> Paste any block into https://mermaid.live or render on GitHub. One diagram per view.

---

## 1. System Context — the complete product

```mermaid
flowchart TB
    subgraph clients["Data Sources"]
        browser["Browser<br/>tracker.js ~1KB, cookieless"]
        spa["SPA / Mobile<br/>npm SDK wrappers"]
        server["Server-side senders<br/>HMAC-signed batches"]
    end

    subgraph viewers["Consumers"]
        owner["Site owner<br/>Dashboard (embedded SPA)"]
        shared["Shared dashboard links<br/>read-only, token"]
        statsapi["Stats API consumers<br/>read-scoped keys / OpenAPI"]
    end

    engine["Kestrel Engine<br/>single Go binary<br/>embedded or distributed mode"]

    geo["MaxMind GeoLite2<br/>optional - download script"]
    storage[("SQLite (default)<br/>or Postgres (distributed)")]

    browser -->|"POST /api/event"| engine
    spa -->|"POST /api/event"| engine
    server -->|"POST /api/event + HMAC"| engine
    geo -.->|"country lookup, IP dropped"| engine
    engine --> storage
    engine -->|"queries"| owner
    engine -->|"/share/:token"| shared
    engine -->|"/api/v1/stats/*"| statsapi
```

---

## 2. Mode Selection — one binary, two topologies

```mermaid
flowchart LR
    flag{"MODE config flag"} -->|"embedded (default)"| e["Single process<br/>SQLite WAL<br/>in-process writer<br/>zero external deps"]
    flag -->|"distributed"| d["server xN behind LB<br/>Redis Streams queue<br/>worker xM consumer groups<br/>shared Postgres"]
```

---

## 3. Embedded Mode (default) — single node for solo devs

```mermaid
flowchart TB
    subgraph binary["Kestrel — single binary, embedded mode"]
        direction TB
        http["HTTP Server :8080<br/>Fiber - rate limit - CORS allowlist"]

        subgraph assets["Embedded assets (go:embed)"]
            tracker["/js/script.js"]
            ui["Dashboard SPA"]
        end

        subgraph pipeline["Ingest pipeline"]
            validate["Validate + enrich<br/>UA parse - bot filter - GeoIP - source rules"]
            identity["Cookieless identity<br/>HMAC daily salt - server-side sessions"]
            spool[("Bounded spool<br/>10,000 events")]
            writer["Batch writer<br/>single goroutine - 500 ev / 200 ms"]
        end

        subgraph tx["One transaction per batch"]
            t1["1. dedup-insert events<br/>ON CONFLICT DO NOTHING"] --> t2["2. upsert sessions"]
            t2 --> t3["3. upsert agg_*_hourly<br/>counters +d, merge HLL"]
            t3 --> t4["4. dead-letter rejects"]
        end

        subgraph jobs["Background scheduler (goroutines)"]
            compactor["Compactor<br/>hourly to daily after 48h"]
            reconciler["Reconciler<br/>recount trailing 48h every 15 min"]
            finalizer["Session finalizer<br/>close idle > 30 min"]
            pruner["Retention pruner<br/>events / dead letters"]
        end

        realtime[("Realtime engine<br/>60 x 1-min buckets in RAM")]
    end

    db[("SQLite<br/>./data/kestrel.db - WAL")]

    http --> validate --> identity --> spool --> writer --> tx
    tx --> db
    jobs --> db
    tracker --> http
    ui --> http
```

---

## 4. Distributed Mode — scale-out via config flag

```mermaid
flowchart TB
    clients["Browsers - SPAs - server-side senders"] --> lb["Load Balancer<br/>any L7 LB"]
    lb --> api1
    lb --> apiN

    subgraph api1["kestrel server #1"]
        h1["HTTP ingest + rate limit"] --> e1["validate - enrich - identity"] --> s1[("bounded spool")]
    end
    subgraph apiN["kestrel server #N (stateless)"]
        hN["HTTP ingest + rate limit"] --> eN["validate - enrich - identity"] --> sN[("bounded spool")]
    end

    subgraph workerdetail["Worker batch transaction (per node)"]
        w1["1. dedup-insert events"] --> w2["2. upsert sessions"]
        w2 --> w3["3. upsert aggregates (+d, merge HLL)"]
        w3 --> w4["4. dead-letter rejects"]
    end

    redis[("Redis Streams<br/>analytics_stream - MAXLEN ~")]

    s1 -->|"XADD batch blob"| redis
    sN -->|"XADD batch blob"| redis
    redis -->|"XREADGROUP group=workers"| wk1["kestrel worker #1"]
    redis -->|"XREADGROUP group=workers"| wkM["kestrel worker #M"]
    wk1 --> workerdetail
    wk1 -.->|"XACK only after COMMIT"| redis
    wkM -.->|"XACK only after COMMIT"| redis
    wk2["watchdog loop"] -.->|"XAUTOCLAIM reclaim<br/>dead consumer messages"| redis

    subgraph sched["Scheduler - leader elected<br/>(Postgres advisory lock)"]
        rec["Reconciler"]
        comp["Compactor"]
        prune["Retention"]
    end

    workerdetail --> pg[("Postgres")]
    wkM --> pg
    sched --> pg
```

---

## 5. Ingestion Sequence — embedded mode write path

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant A as API server
    participant S as Bounded spool
    participant W as Batch writer
    participant D as SQLite / Postgres

    B->>A: POST /api/event (batch <= 50, Bearer public key)
    A->>A: rate limit + key lookup + site-scope check
    A->>A: validate + enrich (UA, bot filter, GeoIP, source)
    A->>A: visitor + session HMAC (cookieless, IP dropped)
    A-->>B: 202 accepted (or 503 backpressure if spool full)
    A->>S: enqueue accepted events
    S->>W: flush at 500 events / 200 ms
    W->>D: BEGIN
    W->>D: INSERT events ON CONFLICT (site_id,id) DO NOTHING
    W->>D: upsert sessions (extend / create)
    W->>D: upsert agg_*_hourly (counters +delta, merge HLL)
    W->>D: COMMIT (aggregates consistent with events, same tx)
```

---

## 6. Distributed Delivery — at-least-once with crash recovery

```mermaid
sequenceDiagram
    autonumber
    participant A as API node
    participant R as Redis Stream
    participant W1 as Worker 1
    participant W2 as Worker 2
    participant P as Postgres

    A->>R: XADD batch blob (MAXLEN ~ trim)
    R->>W1: XREADGROUP group=workers consumer=w1
    W1->>P: BEGIN - dedup-insert - sessions - aggregates - COMMIT
    W1->>R: XACK (only after successful commit)
    Note over W1: worker crashes before ack<br/>message stays in Pending Entries List
    W2->>R: XAUTOCLAIM (reclaim idle pending message)
    R->>W2: redeliver batch
    W2->>P: reprocess: BEGIN - dedup-insert ...
    P-->>W2: 0 new rows inserted (dedup gate)
    Note over W2: no aggregate deltas computed<br/>= no double counting
    W2->>R: XACK
    Note over W2,P: at-least-once delivery + idempotent writes<br/>= exactly-once effects
```

---

## 7. Data Model (ER)

```mermaid
erDiagram
    USERS ||--o{ SITES : owns
    USERS ||--o{ REFRESH_TOKENS : holds
    SITES ||--o{ API_KEYS : "scoped ingest, read, admin"
    SITES ||--o{ SHARE_TOKENS : "public links"
    SITES ||--o{ EVENTS : receives
    SITES ||--o{ SESSIONS : opens
    SITES ||--o{ AGG_HOURLY : rolls up
    SESSIONS ||--o{ EVENTS : contains
    AGG_HOURLY ||--o{ AGG_DAILY : "compacted after 48h"

    EVENTS {
        blob site_id PK
        blob id PK
        text name
        text host
        text path
        text title
        text source
        text medium
        text campaign
        char country
        text os
        text browser
        text device
        blob visitor
        blob session
        json props
        int occurred_at
        int received_at
        int schema_ver
    }
    SESSIONS {
        blob site_id PK
        blob id PK
        blob visitor
        int started_at
        int ended_at
        int events
        text entry_path
        text exit_path
        int is_bounce
    }
    AGG_HOURLY {
        blob site_id PK
        int hour PK
        text dimension PK
        int views
        int events
        int sessions
        int bounces
        int duration_us
        blob visitors_hll
    }
    USERS {
        blob id PK
        text email UK
        text password_hash
    }
    SITES {
        blob id PK
        text domain
        text timezone
        int deleted_at
    }
    API_KEYS {
        blob id PK
        blob site_id FK
        text key_hash UK
        text scope
        int revoked_at
    }
    DEAD_EVENTS {
        blob id PK
        text reason
        json payload
        int received_at
    }
    RECONCILIATION_RUNS {
        blob id PK
        int window_start
        int window_end
        int drift_events
    }
```

---

## 8. Event Lifecycle (state)

```mermaid
stateDiagram-v2
    [*] --> Received: POST /api/event
    Received --> Rejected: bot / invalid / rate limited
    Rejected --> [*]: counted, never stored
    Received --> Spooled: valid and enriched
    Spooled --> DeadLettered: worker-side parse or write failure
    DeadLettered --> Spooled: kestrel replay-dead CLI
    Spooled --> Committed: batch transaction commits
    Committed --> Aggregated: aggregate upserts in same tx
    Aggregated --> Compacted: hourly merged to daily after 48h
    Compacted --> [*]: aggregates kept forever
    Aggregated --> Pruned: raw events past retention
    Pruned --> [*]
```

---

## 9. Read Path — why dashboards are fast

```mermaid
flowchart LR
    ui["Dashboard SPA / Stats API"] --> qc["Query compiler<br/>site timezone - interval - filters"]
    qc --> daily["agg_*_daily<br/>older than 48h"]
    qc --> hourly["agg_*_hourly<br/>last 48h"]
    daily --> merge["Merge in Go<br/>HLL union for visitors<br/>sum counters for totals"]
    hourly --> merge
    qc -->|"exact=1, funnels,<br/>drill-downs"| events["events table<br/>index site_id + occurred_at"]
    qc --> rt["realtime"]
    rt --> ram[("in-memory 60-min ring")]
    merge --> resp["JSON response<br/>p95 < 50 ms at 10M events/month"]
    events --> resp
```

---

## 10. Claim Map — what each mechanism earns

```mermaid
flowchart LR
    subgraph claim["High-throughput distributed analytics engine"]
        d1["Distributed:<br/>multi-node ingest, consumer groups,<br/>ack-based crash recovery"]
        d2["High-throughput:<br/>batched tx writes, single-writer per node,<br/>measured k events per sec"]
        d3["Correct under failure:<br/>at-least-once + idempotent dedup<br/>= exactly-once effects"]
        d4["Self-healing:<br/>reconciler repairs drift every 15 min"]
    end
```

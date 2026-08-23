# Analytics Service Architecture

## Purpose

This project is a standalone analytics backend service. Products such as PaperTrails integrate with it over HTTP and a tracker SDK instead of embedding app-specific analytics code directly into their own backends.

Version 1 keeps the deployment footprint small while drawing clear responsibility boundaries. One Go binary may temporarily host more than one public responsibility, but the architecture treats ingestion, querying, background processing, and reconciliation as separate concerns so the system can evolve cleanly.

## System Boundaries

### Product identity

- This repository is the backend core of a reusable analytics product.
- The first consumer is expected to be PaperTrails, but the system is intentionally product-agnostic.
- Product-specific metadata such as `post_id`, `author_id`, `slug`, or plan names must travel inside event `properties` instead of becoming top-level schema fields.

### Public protocol

- Version 1 uses HTTP/JSON as the public protocol.
- Public gRPC is out of scope for v1.
- Public ingest is site-scoped.
- Public query access is authenticated owner/member access.

## Public Services

### `ingest-api`

Responsibilities:

- Accept browser and server-side analytics events.
- Validate request envelopes and canonical event shape.
- Apply backpressure and return explicit queue acceptance status.
- Forward accepted events into the internal queue for asynchronous processing.

Public endpoints owned by this responsibility:

- `POST /v1/ingest`
- `POST /v1/events`

Notes:

- Browser trackers call ingest with a site-scoped public token or public site key.
- Server-side producers call ingest with a secret API key.
- For v1, `ingest-api` may share a binary with `query-api`, but the responsibility boundary remains separate.

### `query-api`

Responsibilities:

- Serve dashboard and product-facing analytics reads.
- Read short recent windows from canonical events.
- Read historical windows from aggregate tables.
- Enforce site ownership and membership authorization.

Public endpoints owned by this responsibility:

- `GET /v1/sites/:site_id/overview`
- `GET /v1/sites/:site_id/realtime`
- `GET /v1/sites/:site_id/pages`
- `GET /v1/sites/:site_id/sources`

### `auth-api` (later split, optional)

Future responsibility:

- Site creation and management
- User authentication
- Membership management
- API key management

This capability may live in the same service initially, but it is not part of the v1 public analytics query and ingest freeze.

## Internal Services

### `worker`

Responsibilities:

- Consume queued events from Redis or the internal queueing layer.
- Validate event payloads beyond lightweight API checks.
- Normalize timestamps and canonical fields.
- Deduplicate logical events by stable identity.
- Persist raw accepted payloads.
- Persist canonical normalized events.
- Update visitor and session state.
- Send permanently bad events to dead-letter storage.

### `rollup-job`

Responsibilities:

- Compute hourly and daily aggregate tables from canonical events.
- Recompute sliding recent windows so late-arriving events are absorbed.
- Keep aggregate tables query-ready for historical reads.

### `reconcile-job`

Responsibilities:

- Compare aggregate counts against canonical event counts.
- Detect session, visitor, and rollup mismatches.
- Report or repair drift through controlled rebuild jobs.

### `dead-letter handler`

Responsibilities:

- Persist invalid or repeatedly unprocessable events for inspection.
- Preserve enough ingest metadata to debug malformed producers without polluting canonical analytics data.

## Data Model Ownership

### Source-of-truth tables

#### `raw_events`

- Immutable record of accepted input payloads.
- Stores the raw request payload plus ingest metadata.
- Exists for replay, audit, debugging, and forensic comparison.

#### `events`

- Canonical normalized analytics event fact table.
- One row per accepted logical event after normalization and deduplication.
- This is the primary source of truth for analytics calculations.

#### `sessions`

- Persisted site-scoped session records derived from canonical events.
- Stores session boundaries and session-level snapshots such as landing page, referrer, and attribution.

#### `visitors`

- Persisted site-scoped visitor records derived from canonical events.
- Stores first seen and last seen metadata plus durable visitor identity state.

### Derived tables

#### `agg_*`

- Aggregate tables such as hourly or daily site, page, source, geo, and device rollups.
- These tables are derived caches optimized for reads.
- They are never the primary truth and must always be rebuildable from canonical events.

## Request And Data Flow

1. A browser tracker or server-side producer sends an event batch to `POST /v1/ingest`, or a single event to `POST /v1/events`.
2. The API authenticates the caller using either a public site token or a secret API key, depending on the producer type.
3. The API validates the envelope and performs lightweight canonical-shape checks.
4. The API enqueues accepted events and returns accepted/rejected counts plus queue status to the caller.
5. The worker consumes queued events asynchronously.
6. The worker stores an immutable copy of each accepted payload in `raw_events`.
7. The worker normalizes the event into the canonical `events` table, deduplicating by stable event identity.
8. The worker updates `visitors` and `sessions` records as needed.
9. The rollup job computes and refreshes `agg_*` tables from canonical events.
10. The reconcile job compares rollups against canonical counts and flags or repairs mismatches.
11. The query API serves recent windows from canonical events and historical windows from aggregate tables.

## Read Strategy

- Realtime and near-realtime reads come from recent canonical `events` data.
- Historical reads come from `agg_*` rollups.
- Query responses may merge recent canonical data with historical aggregate data when a requested range crosses the freshness boundary.

## Defaults Chosen For Version 1

- Packaging: standalone analytics service
- First consumer: PaperTrails
- Public protocol: HTTP/JSON
- Ingest shape: batch endpoint plus single-event convenience endpoint
- Extension mechanism: product-specific metadata goes into `properties`
- Truth model: `raw_events` is immutable input truth, `events` is canonical analytics truth, `agg_*` tables are derived caches
- Query strategy: canonical recent reads plus aggregate historical reads

## Non-Goals For V1

- Public gRPC APIs
- App-specific top-level event schema forks
- Tight coupling to a single product data model
- Making aggregate tables the only source of truth
- Embedding analytics logic directly into PaperTrails or any other consumer application

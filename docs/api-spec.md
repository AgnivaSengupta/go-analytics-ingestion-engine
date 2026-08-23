# Analytics Service API Specification

## Versioning Policy

- Public API version: `v1`
- Public protocol: HTTP/JSON
- Backward-incompatible API changes require a new version prefix.
- Event schema evolution within `v1` uses `schema_version` inside the event payload.
- Producers must not mix timestamp formats in the same API version.

## Auth Model

### Ingest authentication

- Browser trackers authenticate with a site-scoped public token or public site key.
- Server-side producers authenticate with a secret API key.
- The token or key identifies the target site and scopes all writes to that site.

### Query authentication

- Query endpoints require authenticated owner/member access.
- Public site keys must never authorize query access.

### Auth errors

- `401 Unauthorized` when credentials are missing, malformed, or expired.
- `403 Forbidden` when credentials are valid but do not grant access to the requested site or endpoint.

## Canonical Event Schema

### Required top-level fields

- `event_id`
- `site_id`
- `visitor_id`
- `session_id`
- `event_name`
- `event_type`
- `occurred_at`
- `page_url`
- `page_path`

### Server-populated fields

- `received_at`
- `ip_address`
- `user_agent` when missing in the payload but available from the request
- enrichment fields derived later in the worker, such as parsed device, browser, OS, geo, or attribution dimensions

### Optional top-level fields

- `referrer`
- `user_agent`
- `properties`
- `context`
- `schema_version`

### Field semantics

- `event_id`: stable logical event identifier. Retries of the same logical event must reuse the same value.
- `site_id`: site-scoped tenant identifier. Required for every producer and every endpoint.
- `visitor_id`: durable site-scoped visitor identifier.
- `session_id`: site-scoped session identifier supplied by the producer or tracker.
- `event_name`: semantic event label such as `page_view`, `signup_clicked`, or `checkout_completed`.
- `event_type`: broad category such as `page`, `custom`, or `conversion`.
- `occurred_at`: event time in RFC3339 UTC format.
- `page_url`: full canonical URL observed when the event occurred.
- `page_path`: path-only form of the page URL.
- `properties`: extensible product-specific metadata bag.
- `context`: optional structured context bag for non-core metadata that should not be promoted to typed top-level fields.
- `schema_version`: producer event schema version. Defaults to `1` if omitted in v1 producers.

### Schema rules

- Product-specific fields such as `post_id`, `author_id`, `slug`, `category`, `plan_name`, or internal object IDs must be stored inside `properties`.
- The v1 public contract does not allow app-specific top-level field forks.
- `occurred_at` uses RFC3339 UTC strings in v1. Unix milliseconds are not accepted in the public v1 contract.
- Empty strings for required identifiers are invalid.

### Example event

```json
{
  "event_id": "evt_123",
  "site_id": "site_abc",
  "visitor_id": "vis_1",
  "session_id": "sess_1",
  "event_name": "page_view",
  "event_type": "page",
  "occurred_at": "2026-04-04T12:30:00Z",
  "page_url": "https://papertrails.dev/posts/go-analytics",
  "page_path": "/posts/go-analytics",
  "referrer": "https://google.com",
  "properties": {
    "post_id": "post_99",
    "author_id": "author_7"
  },
  "schema_version": 1
}
```

## Endpoint Specifications

### `POST /v1/ingest`

Purpose:

- Batch ingest endpoint for browser trackers and server-side producers.

Auth mode:

- Browser tracker: site-scoped public token or public site key
- Server producer: secret API key

Request body:

```json
{
  "events": [
    {
      "event_id": "evt_123",
      "site_id": "site_abc",
      "visitor_id": "vis_1",
      "session_id": "sess_1",
      "event_name": "page_view",
      "event_type": "page",
      "occurred_at": "2026-04-04T12:30:00Z",
      "page_url": "https://papertrails.dev/posts/go-analytics",
      "page_path": "/posts/go-analytics",
      "referrer": "https://google.com",
      "properties": {
        "post_id": "post_99",
        "author_id": "author_7"
      },
      "schema_version": 1
    }
  ]
}
```

Required request rules:

- `events` must be a non-empty array.
- Every event must satisfy the canonical event schema.
- All events in the request must belong to the authenticated site scope.

Successful response shape:

```json
{
  "status": "accepted",
  "accepted_events": 1,
  "rejected_events": 0,
  "queue_status": "queued"
}
```

Error codes:

- `400 Bad Request` for malformed JSON or invalid event schema
- `401 Unauthorized` for missing or invalid credentials
- `403 Forbidden` for cross-site or unauthorized writes
- `413 Payload Too Large` for oversized ingest batches
- `429 Too Many Requests` for rate-limited callers
- `503 Service Unavailable` for queue backpressure or ingest unavailability

Conceptual source tables used:

- Write path targets `raw_events`, `events`, `sessions`, and `visitors` asynchronously through the worker.
- No aggregate tables are read on the synchronous accept path.

### `POST /v1/events`

Purpose:

- Single-event convenience endpoint for producers that do not want to build a batch envelope.

Auth mode:

- Same as `POST /v1/ingest`

Request body:

```json
{
  "event_id": "evt_124",
  "site_id": "site_abc",
  "visitor_id": "vis_1",
  "session_id": "sess_1",
  "event_name": "signup_clicked",
  "event_type": "custom",
  "occurred_at": "2026-04-04T12:31:00Z",
  "page_url": "https://papertrails.dev/pricing",
  "page_path": "/pricing",
  "properties": {
    "button_id": "hero-cta"
  },
  "schema_version": 1
}
```

Required request rules:

- Request body must satisfy the canonical event schema.
- The event site must match the authenticated site scope.

Successful response shape:

```json
{
  "status": "accepted",
  "accepted_events": 1,
  "rejected_events": 0,
  "queue_status": "queued"
}
```

Error codes:

- `400 Bad Request`
- `401 Unauthorized`
- `403 Forbidden`
- `429 Too Many Requests`
- `503 Service Unavailable`

Conceptual source tables used:

- Same asynchronous write path as `POST /v1/ingest`

Implementation note:

- The service may internally wrap the event into a one-item ingest batch and send it through the same pipeline.

### `GET /v1/sites/:site_id/overview`

Purpose:

- Return top-line metrics and a time series for a requested range.

Auth mode:

- Authenticated owner/member access only

Required parameters:

- Path: `site_id`
- Query: `from`
- Query: `to`
- Query: `interval` with allowed values `hour` or `day`

Successful response shape:

```json
{
  "site_id": "site_abc",
  "range": {
    "from": "2026-04-01T00:00:00Z",
    "to": "2026-04-04T23:59:59Z",
    "interval": "day"
  },
  "totals": {
    "pageviews": 1200,
    "visitors": 430,
    "sessions": 510,
    "bounce_rate": 0.41,
    "avg_time_seconds": 96.2
  },
  "timeseries": [
    {
      "bucket_start": "2026-04-01T00:00:00Z",
      "pageviews": 320,
      "visitors": 120,
      "sessions": 140
    }
  ]
}
```

Error codes:

- `400 Bad Request` for invalid date ranges or unsupported intervals
- `401 Unauthorized`
- `403 Forbidden`
- `404 Not Found` when the site does not exist or is not accessible
- `422 Unprocessable Entity` for semantically invalid query combinations
- `500 Internal Server Error`

Conceptual source tables used:

- Recent windows may read from canonical `events`
- Historical windows primarily read from `agg_site_hourly` and `agg_site_daily`

### `GET /v1/sites/:site_id/realtime`

Purpose:

- Return near-realtime activity for a site.

Auth mode:

- Authenticated owner/member access only

Required parameters:

- Path: `site_id`

Successful response shape:

```json
{
  "site_id": "site_abc",
  "window_minutes": 30,
  "active_visitors": 18,
  "recent_pageviews": 76,
  "recent_events": 101,
  "top_pages": [
    {
      "page_path": "/posts/go-analytics",
      "pageviews": 14
    }
  ],
  "top_referrers": [
    {
      "referrer": "https://google.com",
      "events": 12
    }
  ],
  "generated_at": "2026-04-04T12:35:00Z"
}
```

Error codes:

- `401 Unauthorized`
- `403 Forbidden`
- `404 Not Found`
- `500 Internal Server Error`

Conceptual source tables used:

- Canonical `events`
- Optionally `sessions` for active-visitor derivation

### `GET /v1/sites/:site_id/pages`

Purpose:

- Return top page performance for a date range.

Auth mode:

- Authenticated owner/member access only

Required parameters:

- Path: `site_id`
- Query: `from`
- Query: `to`
- Optional query: `limit`
- Optional query: `cursor`

Successful response shape:

```json
{
  "site_id": "site_abc",
  "range": {
    "from": "2026-04-01T00:00:00Z",
    "to": "2026-04-04T23:59:59Z"
  },
  "pages": [
    {
      "page_url": "https://papertrails.dev/posts/go-analytics",
      "page_path": "/posts/go-analytics",
      "pageviews": 240,
      "visitors": 180,
      "avg_time_seconds": 102.4,
      "entry_count": 70
    }
  ],
  "next_cursor": null
}
```

Error codes:

- `400 Bad Request`
- `401 Unauthorized`
- `403 Forbidden`
- `404 Not Found`
- `422 Unprocessable Entity`
- `500 Internal Server Error`

Conceptual source tables used:

- `agg_page_daily` for historical ranges
- canonical `events` for recent windows or freshness gaps

### `GET /v1/sites/:site_id/sources`

Purpose:

- Return source, medium, campaign, and referrer breakdowns for a date range.

Auth mode:

- Authenticated owner/member access only

Required parameters:

- Path: `site_id`
- Query: `from`
- Query: `to`
- Optional query: `limit`
- Optional query: `cursor`

Successful response shape:

```json
{
  "site_id": "site_abc",
  "range": {
    "from": "2026-04-01T00:00:00Z",
    "to": "2026-04-04T23:59:59Z"
  },
  "sources": [
    {
      "source": "google",
      "medium": "organic",
      "campaign": null,
      "referrer": "https://google.com",
      "visitors": 110,
      "sessions": 130
    }
  ],
  "next_cursor": null
}
```

Error codes:

- `400 Bad Request`
- `401 Unauthorized`
- `403 Forbidden`
- `404 Not Found`
- `422 Unprocessable Entity`
- `500 Internal Server Error`

Conceptual source tables used:

- `agg_source_daily` for historical ranges
- canonical `events` and `sessions` for recent windows or freshness gaps

## Error Model

Error responses should use a stable envelope:

```json
{
  "error": {
    "code": "invalid_request",
    "message": "occurred_at must be a valid RFC3339 timestamp",
    "details": {
      "field": "occurred_at"
    }
  }
}
```

Error model rules:

- `code` is stable and machine-readable.
- `message` is safe for operator or developer display.
- `details` is optional structured context.
- Validation errors should identify the failing field when possible.

Recommended error codes:

- `invalid_json`
- `invalid_request`
- `unauthorized`
- `forbidden`
- `site_not_found`
- `rate_limited`
- `payload_too_large`
- `backpressure`
- `internal_error`

## Idempotency Rules

- `event_id` must be stable across retries for the same logical event.
- The canonical uniqueness target is `(site_id, event_id)`.
- Retried events must not inflate analytics counts if the original event was already accepted and persisted.
- Producers should generate event IDs client-side or producer-side before sending the event.
- The API may accept duplicate submissions at the HTTP layer, but the worker and canonical store must deduplicate them before they affect analytics truth.

## Source Tables By Responsibility

- Immutable input truth: `raw_events`
- Canonical analytics truth: `events`
- Session truth: `sessions`
- Visitor truth: `visitors`
- Historical read acceleration: `agg_*`

## V1 Review Checklist

- PaperTrails pageview and custom event data fit without needing new top-level fields.
- All future producers can use the same canonical schema.
- Query endpoints do not require direct aggregate implementation knowledge from consumers.
- Retries are safe because `event_id` is stable and deduplicated.
- The public contract supports a standalone analytics product rather than a single-app embedded helper.

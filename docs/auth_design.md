# Auth & Authorization Design — Analytics Engine

## Scope: Frontend Events Only (Current Phase)

The engine currently accepts **browser-originated events only**, sent by a tracker SDK embedded in client JavaScript. No server-side producers exist yet.

This means auth simplifies to **two tiers only**:

| Consumer | Credential | Endpoints |
|---|---|---|
| **Browser Tracker / SDK** | Public Site Key | `POST /v1/ingest`, `POST /v1/events` |
| **Dashboard / Owner** | JWT (session token) | `GET /v1/sites/:site_id/*` |

> [!NOTE]
> Secret API keys for server-side producers are **out of scope** for this phase. The schema below keeps a `key_type` column so they slot in cleanly later — no migrations needed.

---

## Tier 1: Ingest Auth (Public Site Key)

### What the key is

A **public site key** is a token that:
- Is **safe to embed in JavaScript** — anyone can read it in DevTools, and that's fine
- Grants **write-only** access scoped to exactly one `site_id`
- Identifies which site the events belong to, so the caller doesn't need to be trusted

### How it's sent

The SDK attaches it as a `Bearer` token on every ingest request:

```
POST /v1/ingest HTTP/1.1
Authorization: Bearer pk_site_abc_xxxxxxxxxxxxxxxx
Content-Type: application/json
```

### What the server does with it

1. Extract the raw key from the `Authorization: Bearer ...` header
2. SHA-256 hash it → look up `api_keys` table
3. Confirm `key_type = 'public'` and `revoked_at IS NULL`
4. Read the `site_id` from the matched row
5. Validate that every event in the body has the same `site_id` → `403` if not

> [!IMPORTANT]
> The raw key is **never stored**. Only its SHA-256 hash lives in the DB. The key is shown to the site owner once at creation time (same model as GitHub PATs or Stripe keys).

---

## Tier 2: Query Auth (JWT)

Dashboard reads (`GET /v1/sites/:site_id/*`) require a **JWT** issued at login.

- The JWT carries a `user_id` and a list of `site_ids` the user has access to.
- The middleware checks that the requested `:site_id` is in the token's membership claim.
- A public site key **must never** unlock a query endpoint — return `403 Forbidden`.

---

## Database Schema

```sql
CREATE TABLE sites (
    id          TEXT PRIMARY KEY,       -- e.g. 'site_abc'
    name        TEXT NOT NULL,
    owner_id    TEXT NOT NULL,          -- links to your users table
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE api_keys (
    id          TEXT PRIMARY KEY,       -- opaque key ID shown in the dashboard
    site_id     TEXT NOT NULL REFERENCES sites(id),
    key_hash    TEXT NOT NULL UNIQUE,   -- SHA-256(raw_key), never store plaintext
    key_type    TEXT NOT NULL DEFAULT 'public', -- 'public' now; 'secret' later
    label       TEXT,                   -- e.g. "Production tracker"
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at  TIMESTAMPTZ             -- NULL means active
);

CREATE INDEX ON api_keys (key_hash) WHERE revoked_at IS NULL;
```

---

## Go Implementation

### `internal/auth/middleware.go`

```go
package auth

import (
    "context"
    "crypto/sha256"
    "encoding/hex"

    "github.com/gofiber/fiber/v2"
    "github.com/jackc/pgx/v5/pgxpool"
)

type AuthedSite struct {
    SiteID string
}

// IngestAuthMiddleware validates a public site key for browser ingest endpoints.
func IngestAuthMiddleware(db *pgxpool.Pool) fiber.Handler {
    return func(c *fiber.Ctx) error {
        raw := bearerToken(c)
        if raw == "" {
            return c.Status(fiber.StatusUnauthorized).JSON(apiErr("unauthorized", "missing site key"))
        }

        hash := sha256Hex(raw)

        var siteID string
        err := db.QueryRow(context.Background(),
            `SELECT site_id FROM api_keys
             WHERE key_hash = $1
               AND key_type = 'public'
               AND revoked_at IS NULL`,
            hash,
        ).Scan(&siteID)
        if err != nil {
            return c.Status(fiber.StatusUnauthorized).JSON(apiErr("unauthorized", "invalid or revoked site key"))
        }

        c.Locals("authed_site", AuthedSite{SiteID: siteID})
        return c.Next()
    }
}

// QueryAuthMiddleware validates a JWT for dashboard read endpoints.
func QueryAuthMiddleware(jwtSecret []byte) fiber.Handler {
    return func(c *fiber.Ctx) error {
        // 1. Parse Bearer JWT from Authorization header
        // 2. Verify signature with jwtSecret
        // 3. Extract claims: user_id, site_ids []string
        // 4. Confirm c.Params("site_id") is in site_ids → else 403
        return c.Next()
    }
}

func bearerToken(c *fiber.Ctx) string {
    h := c.Get("Authorization")
    if len(h) > 7 && h[:7] == "Bearer " {
        return h[7:]
    }
    return ""
}

func sha256Hex(s string) string {
    sum := sha256.Sum256([]byte(s))
    return hex.EncodeToString(sum[:])
}

func apiErr(code, msg string) fiber.Map {
    return fiber.Map{"error": fiber.Map{"code": code, "message": msg}}
}
```

### `internal/auth/scope.go` — site_id enforcement

```go
package auth

import "github.com/gofiber/fiber/v2"

// AssertSiteScope returns 403 if the event's site_id doesn't match the
// authenticated site from IngestAuthMiddleware.
func AssertSiteScope(c *fiber.Ctx, eventSiteID string) error {
    authed, ok := c.Locals("authed_site").(AuthedSite)
    if !ok || authed.SiteID != eventSiteID {
        return c.Status(fiber.StatusForbidden).JSON(
            apiErr("forbidden", "event site_id does not match authenticated site"),
        )
    }
    return nil
}
```

### Wiring it into the router (`cmd/api/main.go`)

```go
func newApp(db *pgxpool.Pool, jwtSecret []byte) *fiber.App {
    app := fiber.New(...)

    // Public write group — public site key required
    ingest := app.Group("/v1", auth.IngestAuthMiddleware(db))
    ingest.Post("/ingest", handleIngest)
    ingest.Post("/events", handleSingleEvent)

    // Authenticated read group — JWT required
    sites := app.Group("/v1/sites", auth.QueryAuthMiddleware(jwtSecret))
    sites.Get("/:site_id/overview", func(c *fiber.Ctx) error { return handleOverview(c, db) })
    sites.Get("/:site_id/realtime", func(c *fiber.Ctx) error { return handleRealtime(c, db) })
    sites.Get("/:site_id/pages",    func(c *fiber.Ctx) error { return handlePages(c, db) })
    sites.Get("/:site_id/sources",  func(c *fiber.Ctx) error { return handleSources(c, db) })

    return app
}
```

### site_id check inside `handleNormalizedPayload`

```go
func handleNormalizedPayload(c *fiber.Ctx, payload analytics.Payload) error {
    // Enforce site scope on every incoming event
    for i := range payload.Events {
        if err := auth.AssertSiteScope(c, payload.Events[i].SiteID); err != nil {
            return err
        }
    }
    // ... existing normalization + queue logic unchanged
}
```

---

## SDK Responsibilities (What the Browser SDK Does)

The SDK hides all of this from the calling app:

```javascript
const tracker = new AnalyticsTracker({
    siteKey: 'pk_site_abc_xxxxxxxxxxxxxxxx', // shown once in dashboard
    endpoint: 'https://analytics.example.dev',
});

tracker.track('page_view');
tracker.track('signup_clicked', { button_id: 'hero-cta' });
```

Internally the SDK:

| Responsibility | How |
|---|---|
| Credential | Holds `siteKey`, sends as `Authorization: Bearer` |
| `visitor_id` | UUID stored in `localStorage`, survives page reloads |
| `session_id` | UUID stored in `sessionStorage`, resets on new tab/close |
| `event_id` | UUID v4 generated per event (idempotency key for retries) |
| `occurred_at` | `new Date().toISOString()` — RFC3339 from browser |
| `page_url` / `page_path` | `window.location.href` / `pathname` |
| `referrer` | `document.referrer` |
| `user_agent` | `navigator.userAgent` (server also captures from header) |
| Batching | Buffers events, flushes on `visibilitychange` or size limit |
| Retries | Exponential backoff on `5xx` / network failure |

---

## Auth Flow

```
Browser / SDK                  Analytics API                     Postgres
     |                               |                               |
     |-- POST /v1/ingest ----------->|                               |
     |   Authorization: Bearer       |                               |
     |   pk_site_abc_xxxxx           |-- SELECT site_id              |
     |                               |   WHERE key_hash = sha256(key)|
     |                               |   AND key_type = 'public'     |
     |                               |   AND revoked_at IS NULL  --->|
     |                               |<-- site_id = 'site_abc'  -----|
     |                               |                               |
     |                               |-- assert every event.site_id  |
     |                               |   == 'site_abc'               |
     |                               |                               |
     |                               |-- enqueue + 202 Accepted ---->|
     |<-- 202 Accepted --------------|                               |

Dashboard                      Analytics API
     |                               |
     |-- GET /v1/sites/site_abc/ --->|
     |   Authorization: Bearer JWT   |
     |                               |-- verify JWT sig
     |                               |-- site_abc ∈ JWT.site_ids?
     |                               |-- query DB
     |<-- 200 { ... } --------------|
```

---

## Summary

| Question | Answer |
|---|---|
| How many credential types right now? | **One** — public site key for ingest |
| Can public key access query endpoints? | No — `403 Forbidden` |
| How is the key stored? | SHA-256 hash only, never plaintext |
| How is site scoping enforced? | Key → `site_id` DB lookup; every event body checked |
| What does the SDK own? | `visitor_id`, `session_id`, `event_id`, batching, retries, field population |
| When does the secret key come in? | When you add server-side producers; add `key_type = 'secret'` row, middleware unchanged |

// Package ingest accepts tracker events over HTTP, buffers them in a ring
// and writes them to the event store in batches.
package ingest

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
	"github.com/AgnivaSengupta/analytics-engine/internal/enrich"
	"github.com/AgnivaSengupta/analytics-engine/internal/events"
	"github.com/gofiber/fiber/v2"
	"github.com/oschwald/geoip2-golang"
)

const maxEventsPerRequest = 500

// KeyResolver maps a raw ingest key to its site ID. It returns ("", nil)
// for an unknown or revoked key and an error only when the lookup failed.
type KeyResolver func(ctx context.Context, rawKey string) (string, error)

// KeyCache caches key→site lookups for ttl, including misses, so ingest
// traffic does not hit SQLite on every request. Revoking a key takes
// effect within ttl.
type KeyCache struct {
	resolve KeyResolver
	ttl     time.Duration
	mu      sync.RWMutex
	m       map[string]keyEntry
}

type keyEntry struct {
	site string // "" = invalid key
	exp  time.Time
}

func NewKeyCache(resolve KeyResolver, ttl time.Duration) *KeyCache {
	return &KeyCache{resolve: resolve, ttl: ttl, m: map[string]keyEntry{}}
}

// Site returns the site for rawKey, or "" if the key is invalid.
func (k *KeyCache) Site(ctx context.Context, rawKey string) (string, error) {
	now := time.Now()
	k.mu.RLock()
	e, ok := k.m[rawKey]
	k.mu.RUnlock()
	if ok && now.Before(e.exp) {
		return e.site, nil
	}
	site, err := k.resolve(ctx, rawKey)
	if err != nil {
		return "", err // lookup failed: don't cache
	}
	k.mu.Lock()
	// shortcut: a flood of random keys resets the cache instead of evicting LRU; fine below ~10k live keys.
	if len(k.m) >= 10_000 {
		k.m = map[string]keyEntry{}
	}
	k.m[rawKey] = keyEntry{site: site, exp: now.Add(k.ttl)}
	k.mu.Unlock()
	return site, nil
}

// Handler serves POST /v1/ingest: {"events": [...]} authenticated with
// "Authorization: Bearer <ingest key>".
func Handler(ring *Ring[events.Row], keys *KeyCache, geoDB *geoip2.Reader) fiber.Handler {
	return func(c *fiber.Ctx) error {
		raw := strings.TrimPrefix(c.Get(fiber.HeaderAuthorization), "Bearer ")
		if raw == "" || raw == c.Get(fiber.HeaderAuthorization) {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "missing ingest key"})
		}
		siteID, err := keys.Site(c.UserContext(), raw)
		if err != nil {
			return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"error": "key lookup failed"})
		}
		if siteID == "" {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "invalid or revoked ingest key"})
		}

		var payload analytics.Payload
		if err := json.Unmarshal(c.Body(), &payload); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid json"})
		}
		if len(payload.Events) == 0 || len(payload.Events) > maxEventsPerRequest {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "send between 1 and 500 events"})
		}

		now := time.Now().UTC()
		ip, ua := c.IP(), c.Get(fiber.HeaderUserAgent)
		rows := make([]events.Row, 0, len(payload.Events))
		rejected := []fiber.Map{}
		bots := 0
		for i := range payload.Events {
			ev := &payload.Events[i]
			if ev.SiteID == "" {
				ev.SiteID = siteID
			}
			if ev.SiteID != siteID {
				return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "event site_id does not match the ingest key"})
			}
			if err := ev.Normalize(now, ip, ua, true); err != nil {
				rejected = append(rejected, fiber.Map{"index": i, "error": err.Error()})
				continue
			}
			row, bot := toRow(ev, now, geoDB)
			if bot {
				bots++
				continue
			}
			rows = append(rows, row)
		}

		if len(rows) > 0 && !ring.PushBatch(rows) {
			c.Set(fiber.HeaderRetryAfter, "1")
			return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"error": "ingest buffer full, retry shortly"})
		}
		status := fiber.StatusAccepted
		if len(rows) == 0 && bots == 0 {
			status = fiber.StatusBadRequest
		}
		return c.Status(status).JSON(fiber.Map{
			"accepted_events": len(rows),
			"rejected_events": len(rejected),
			"errors":          rejected,
		})
	}
}

// toRow turns a validated event into a stored row. Clock skew is capped:
// a timestamp in the future is replaced by the receive time.
func toRow(ev *analytics.Event, now time.Time, geoDB *geoip2.Reader) (events.Row, bool) {
	f := enrich.Derive(ev.PageURL, ev.Referrer, ev.UserAgent, ev.IPAddress, geoDB)
	ts, _ := ev.OccurredAtTime() // already validated by Normalize
	if ts.After(now.Add(5 * time.Minute)) {
		ts = now
	}
	name := ev.EventName
	if name == "page_view" || name == "pageview" {
		name = "pageview"
	}
	title, _ := ev.Properties["title"].(string)
	props, _ := json.Marshal(ev.Properties)
	return events.Row{
		SiteID: ev.SiteID, EventID: ev.EventID, Name: name,
		Host: enrich.Host(ev.PageURL), Path: ev.PagePath, Title: title,
		RefHost: f.RefHost, Source: f.Source, Medium: f.Medium, Campaign: f.Campaign,
		Country: f.Country, OS: f.OS, Browser: f.Browser, Device: f.Device,
		Visitor: ev.VisitorID, Session: ev.SessionID, Props: string(props), TS: ts,
	}, f.Bot
}

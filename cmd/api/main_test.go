package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
	"github.com/AgnivaSengupta/analytics-engine/internal/auth"
	"github.com/AgnivaSengupta/analytics-engine/internal/queue"
	"github.com/gofiber/fiber/v2"
)

func newIngestTestApp() *fiber.App {
	app := fiber.New()
	withAuthedSite := func(handler fiber.Handler) fiber.Handler {
		return func(c *fiber.Ctx) error {
			c.Locals("authed_site", auth.AuthedSite{SiteID: "site_1"})
			return handler(c)
		}
	}
	app.Post("/v1/ingest", withAuthedSite(handleIngest))
	app.Post("/v1/events", withAuthedSite(handleSingleEvent))
	return app
}

func TestNormalizeEventRequiresCanonicalFields(t *testing.T) {
	err := normalizeEvent(&analytics.Event{EventType: "page"}, "127.0.0.1", "ua", time.Now().UTC())
	if err == nil {
		t.Fatal("expected validation error for missing canonical fields")
	}
}

func TestNormalizeEventPopulatesServerFields(t *testing.T) {
	event := &analytics.Event{
		EventID:    "evt_1",
		SiteID:     "site_1",
		VisitorID:  "visitor_1",
		SessionID:  "session_1",
		EventName:  "page_view",
		EventType:  "page",
		OccurredAt: "2026-04-04T12:30:00Z",
		PageURL:    "https://papertrails.dev/posts/go-analytics",
		PagePath:   "/posts/go-analytics",
	}

	now := time.Date(2026, 4, 4, 12, 35, 0, 0, time.UTC)
	if err := normalizeEvent(event, "127.0.0.1", "fallback-ua", now); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if event.ReceivedAt != now.Format(time.RFC3339) {
		t.Fatalf("expected received_at %q, got %q", now.Format(time.RFC3339), event.ReceivedAt)
	}
	if event.UserAgent != "fallback-ua" {
		t.Fatalf("expected fallback user agent, got %q", event.UserAgent)
	}
	if event.IPAddress != "127.0.0.1" {
		t.Fatalf("expected IP enrichment, got %q", event.IPAddress)
	}
	if event.SchemaVersion != 1 {
		t.Fatalf("expected schema version 1, got %d", event.SchemaVersion)
	}
}

func TestHandleIngestAcceptsCanonicalBatch(t *testing.T) {
	queue.EventChan = make(chan []byte, 10)
	app := newIngestTestApp()

	body := `{"events":[{"event_id":"evt_1","site_id":"site_1","visitor_id":"visitor_1","session_id":"session_1","event_name":"page_view","event_type":"page","occurred_at":"2026-04-04T12:30:00Z","page_url":"https://papertrails.dev/posts/go-analytics","page_path":"/posts/go-analytics"}]}`
	req := httptest.NewRequest("POST", "/v1/ingest", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "test-agent")

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.StatusCode != 202 {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["status"] != "accepted" {
		t.Fatalf("expected accepted status, got %#v", payload["status"])
	}
	if payload["accepted_events"] != float64(1) {
		t.Fatalf("expected 1 accepted event, got %#v", payload["accepted_events"])
	}

	select {
	case raw := <-queue.EventChan:
		var event analytics.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("unmarshal queued event: %v", err)
		}
		if event.ReceivedAt == "" {
			t.Fatal("expected received_at to be populated")
		}
		if event.UserAgent != "test-agent" {
			t.Fatalf("expected queued event to inherit user agent, got %q", event.UserAgent)
		}
	default:
		t.Fatal("expected event to be queued")
	}
}

func TestHandleIngestReturnsPartiallyInvalidForMixedBatch(t *testing.T) {
	queue.EventChan = make(chan []byte, 10)
	app := newIngestTestApp()

	body := `{"events":[{"event_id":"evt_1","site_id":"site_1","visitor_id":"visitor_1","session_id":"session_1","event_name":"page_view","event_type":"page","occurred_at":"2026-04-04T12:30:00Z","page_url":"https://papertrails.dev/posts/go-analytics","page_path":"/posts/go-analytics"},{"event_id":"evt_2","site_id":"site_1","event_name":"page_view","event_type":"page","occurred_at":"2026-04-04T12:31:00Z","page_url":"https://papertrails.dev/pricing","page_path":"/pricing"}]}`
	req := httptest.NewRequest("POST", "/v1/ingest", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.StatusCode != 202 {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["status"] != "partially_invalid" {
		t.Fatalf("expected partially_invalid status, got %#v", payload["status"])
	}
	if payload["accepted_events"] != float64(1) {
		t.Fatalf("expected 1 accepted event, got %#v", payload["accepted_events"])
	}
	if payload["rejected_events"] != float64(1) {
		t.Fatalf("expected 1 rejected event, got %#v", payload["rejected_events"])
	}
}

func TestHandleSingleEventAcceptsCanonicalEvent(t *testing.T) {
	queue.EventChan = make(chan []byte, 10)
	app := newIngestTestApp()

	body := `{"event_id":"evt_9","site_id":"site_1","visitor_id":"visitor_1","session_id":"session_1","event_name":"signup_clicked","event_type":"custom","occurred_at":"2026-04-04T12:31:00Z","page_url":"https://papertrails.dev/pricing","page_path":"/pricing"}`
	req := httptest.NewRequest("POST", "/v1/events", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.StatusCode != 202 {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["status"] != "accepted" {
		t.Fatalf("expected accepted status, got %#v", payload["status"])
	}
}

func TestHandleIngestRejectsCrossSiteBatch(t *testing.T) {
	queue.EventChan = make(chan []byte, 10)
	app := newIngestTestApp()

	body := `{"events":[{"event_id":"evt_1","site_id":"site_2","visitor_id":"visitor_1","session_id":"session_1","event_name":"page_view","event_type":"page","occurred_at":"2026-04-04T12:30:00Z","page_url":"https://papertrails.dev/posts/go-analytics","page_path":"/posts/go-analytics"}]}`
	req := httptest.NewRequest("POST", "/v1/ingest", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.StatusCode != fiber.StatusForbidden {
		t.Fatalf("expected 403, got %d", resp.StatusCode)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	errorPayload, ok := payload["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected error envelope, got %#v", payload)
	}
	if errorPayload["code"] != "forbidden" {
		t.Fatalf("expected forbidden error code, got %#v", errorPayload["code"])
	}

	select {
	case raw := <-queue.EventChan:
		t.Fatalf("expected no event to be queued, got %q", string(raw))
	default:
	}
}

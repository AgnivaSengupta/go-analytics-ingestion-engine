package analytics

import (
	"strings"
	"testing"
	"time"
)

func validEvent() Event {
	return Event{
		EventID:       "evt_1",
		SiteID:        "site_1",
		VisitorID:     "visitor_1",
		SessionID:     "session_1",
		EventName:     "page_view",
		EventType:     "page",
		OccurredAt:    "2026-04-04T12:30:00Z",
		ReceivedAt:    "2026-04-04T12:30:01Z",
		PageURL:       "https://papertrails.dev/posts/go-analytics",
		PagePath:      "/posts/go-analytics",
		Referrer:      "https://google.com/search?q=analytics",
		UserAgent:     "test-agent",
		IPAddress:     "127.0.0.1",
		SchemaVersion: 1,
	}
}

func TestNormalizePopulatesSafeDefaults(t *testing.T) {
	now := time.Date(2026, 4, 4, 12, 35, 0, 0, time.UTC)
	event := &Event{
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

	if err := event.Normalize(now, "127.0.0.1", "test-agent", false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if event.ReceivedAt != now.Format(time.RFC3339) {
		t.Fatalf("expected received_at %q, got %q", now.Format(time.RFC3339), event.ReceivedAt)
	}
	if event.IPAddress != "127.0.0.1" {
		t.Fatalf("expected ip address to be populated, got %q", event.IPAddress)
	}
	if event.UserAgent != "test-agent" {
		t.Fatalf("expected user agent to be populated, got %q", event.UserAgent)
	}
	if event.SchemaVersion != 1 {
		t.Fatalf("expected schema_version 1, got %d", event.SchemaVersion)
	}
}

func TestNormalizeRejectsInvalidOccurredAt(t *testing.T) {
	event := &Event{
		EventID:    "evt_1",
		SiteID:     "site_1",
		VisitorID:  "visitor_1",
		SessionID:  "session_1",
		EventName:  "page_view",
		EventType:  "page",
		OccurredAt: "not-a-time",
		PageURL:    "https://papertrails.dev/posts/go-analytics",
		PagePath:   "/posts/go-analytics",
	}

	if err := event.Normalize(time.Now().UTC(), "127.0.0.1", "test-agent", false); err == nil {
		t.Fatal("expected invalid occurred_at to fail")
	}
}

func TestOccurredAtTimeParsesRFC3339(t *testing.T) {
	event := Event{OccurredAt: "2026-04-04T12:30:00Z"}
	got, err := event.OccurredAtTime()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Format(time.RFC3339) != "2026-04-04T12:30:00Z" {
		t.Fatalf("expected canonical UTC time, got %s", got.Format(time.RFC3339))
	}
}

func TestIdempotencyKey(t *testing.T) {
	event := validEvent()
	if got := event.IdempotencyKey(); got != "site_1|evt_1" {
		t.Fatalf("expected site_1|evt_1, got %q", got)
	}

	// The boundary is scoped per site: the same event_id under a different
	// site is a different event.
	other := event
	other.SiteID = "site_2"
	if other.IdempotencyKey() == event.IdempotencyKey() {
		t.Fatal("expected different sites to produce different idempotency keys")
	}
}

func TestValidateAcceptsFullyValidEvent(t *testing.T) {
	event := validEvent()
	if err := event.Validate(); err != nil {
		t.Fatalf("expected valid event to pass, got %v", err)
	}
}

func TestValidateRequiresEveryMandatoryField(t *testing.T) {
	cases := []struct {
		name  string
		mutat func(*Event)
		field string
	}{
		{"event_id", func(e *Event) { e.EventID = "" }, "event_id"},
		{"event_id_whitespace", func(e *Event) { e.EventID = "   " }, "event_id"},
		{"site_id", func(e *Event) { e.SiteID = "" }, "site_id"},
		{"visitor_id", func(e *Event) { e.VisitorID = "" }, "visitor_id"},
		{"session_id", func(e *Event) { e.SessionID = "" }, "session_id"},
		{"event_name", func(e *Event) { e.EventName = "" }, "event_name"},
		{"event_type", func(e *Event) { e.EventType = "" }, "event_type"},
		{"occurred_at", func(e *Event) { e.OccurredAt = "" }, "occurred_at"},
		{"page_url", func(e *Event) { e.PageURL = "" }, "page_url"},
		{"page_path", func(e *Event) { e.PagePath = "" }, "page_path"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			event := validEvent()
			tc.mutat(&event)

			err := event.Validate()
			if err == nil {
				t.Fatalf("expected validation failure for blank %s", tc.field)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("expected error to mention %q, got %q", tc.field, err.Error())
			}
		})
	}
}

func TestValidateTimestamps(t *testing.T) {
	cases := []struct {
		name  string
		mutat func(*Event)
		want  string
	}{
		{"occurred_at_not_rfc3339", func(e *Event) { e.OccurredAt = "2026-04-04 12:30:00" }, "occurred_at"},
		{"occurred_at_garbage", func(e *Event) { e.OccurredAt = "yesterday" }, "occurred_at"},
		{"received_at_not_rfc3339", func(e *Event) { e.ReceivedAt = "12:30" }, "received_at"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			event := validEvent()
			tc.mutat(&event)

			err := event.Validate()
			if err == nil {
				t.Fatal("expected validation failure")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error to mention %q, got %q", tc.want, err.Error())
			}
		})
	}
}

func TestValidatePageURLMustBeAbsolute(t *testing.T) {
	cases := []struct {
		name string
		url  string
	}{
		{"relative_path", "/posts/go-analytics"},
		{"host_only", "papertrails.dev"},
		{"scheme_only", "https://"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			event := validEvent()
			event.PageURL = tc.url

			if err := event.Validate(); err == nil {
				t.Fatalf("expected page_url %q to be rejected", tc.url)
			}
		})
	}
}

func TestValidatePagePathMustStartWithSlash(t *testing.T) {
	event := validEvent()
	event.PagePath = "posts/go-analytics"

	err := event.Validate()
	if err == nil {
		t.Fatal("expected page_path without leading slash to be rejected")
	}
}

func TestValidateReferrer(t *testing.T) {
	t.Run("empty_is_allowed", func(t *testing.T) {
		event := validEvent()
		event.Referrer = ""
		if err := event.Validate(); err != nil {
			t.Fatalf("expected empty referrer to pass, got %v", err)
		}
	})

	t.Run("must_be_absolute_when_provided", func(t *testing.T) {
		event := validEvent()
		event.Referrer = "google.com/search"
		if err := event.Validate(); err == nil {
			t.Fatal("expected relative referrer to be rejected")
		}
	})
}

func TestValidateSchemaVersion(t *testing.T) {
	event := validEvent()
	event.SchemaVersion = 0

	if err := event.Validate(); err == nil {
		t.Fatal("expected schema_version < 1 to be rejected")
	}
}

func TestNormalizeTrimsWhitespace(t *testing.T) {
	event := &Event{
		EventID:    "  evt_1  ",
		SiteID:     " site_1 ",
		VisitorID:  " visitor_1 ",
		SessionID:  " session_1 ",
		EventName:  " page_view ",
		EventType:  " page ",
		OccurredAt: " 2026-04-04T12:30:00Z ",
		PageURL:    " https://papertrails.dev/posts ",
		PagePath:   " /posts ",
	}

	if err := event.Normalize(time.Now().UTC(), "127.0.0.1", "test-agent", false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if event.EventID != "evt_1" || event.SiteID != "site_1" || event.VisitorID != "visitor_1" {
		t.Fatalf("expected trimmed identifiers, got %q/%q/%q", event.EventID, event.SiteID, event.VisitorID)
	}
	if event.PagePath != "/posts" {
		t.Fatalf("expected trimmed page_path, got %q", event.PagePath)
	}
}

func TestNormalizeGeneratedEventID(t *testing.T) {
	t.Run("generates_when_allowed", func(t *testing.T) {
		event := validEvent()
		event.EventID = ""
		if err := event.Normalize(time.Now().UTC(), "127.0.0.1", "test-agent", true); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.HasPrefix(event.EventID, "evt_") || len(event.EventID) != len("evt_")+32 {
			t.Fatalf("expected generated evt_ id (16 hex bytes), got %q", event.EventID)
		}
	})

	t.Run("rejects_missing_when_not_allowed", func(t *testing.T) {
		event := validEvent()
		event.EventID = ""
		if err := event.Normalize(time.Now().UTC(), "127.0.0.1", "test-agent", false); err == nil {
			t.Fatal("expected missing event_id to fail when generation is disallowed")
		}
	})

	t.Run("keeps_existing", func(t *testing.T) {
		event := validEvent()
		if err := event.Normalize(time.Now().UTC(), "127.0.0.1", "test-agent", true); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if event.EventID != "evt_1" {
			t.Fatalf("expected existing event_id preserved, got %q", event.EventID)
		}
	})
}

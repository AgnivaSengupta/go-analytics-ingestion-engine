package main

import (
	"encoding/json"
	"testing"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
)

func TestEnrichEventAddsDerivedContext(t *testing.T) {
	event := analytics.Event{
		EventID:    "evt_1",
		SiteID:     "site_1",
		VisitorID:  "visitor_1",
		SessionID:  "session_1",
		EventName:  "page_view",
		EventType:  "page",
		OccurredAt: "2026-04-05T10:00:00Z",
		ReceivedAt: "2026-04-05T10:00:01Z",
		PageURL:    "https://papertrails.dev/posts/go-analytics?utm_source=newsletter&utm_medium=email&utm_campaign=launch",
		PagePath:   "/posts/go-analytics",
		Referrer:   "https://google.com/search?q=analytics",
		UserAgent:  "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X)",
		IPAddress:  "127.0.0.1",
	}

	enriched, err := enrichEvent(event, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if contextString(enriched.Context, "source") != "newsletter" {
		t.Fatalf("expected source newsletter, got %#v", contextString(enriched.Context, "source"))
	}
	if contextString(enriched.Context, "medium") != "email" {
		t.Fatalf("expected medium email, got %#v", contextString(enriched.Context, "medium"))
	}
	if contextString(enriched.Context, "campaign") != "launch" {
		t.Fatalf("expected campaign launch, got %#v", contextString(enriched.Context, "campaign"))
	}
	if contextString(enriched.Context, "geo_country") != "Local" {
		t.Fatalf("expected Local geo_country, got %#v", contextString(enriched.Context, "geo_country"))
	}
}

func TestSerializeDeadLetterPayloadWrapsInvalidJSON(t *testing.T) {
	got := serializeDeadLetterPayload([]byte("not-json"))
	if !json.Valid([]byte(got)) {
		t.Fatalf("expected valid JSON payload, got %q", got)
	}
	if got == "not-json" {
		t.Fatalf("expected wrapped JSON payload, got %q", got)
	}
}

func TestDeriveSourceDefaultsToDirect(t *testing.T) {
	source, medium := deriveSource("")
	if source != "direct" || medium != "none" {
		t.Fatalf("expected direct/none, got %s/%s", source, medium)
	}
}

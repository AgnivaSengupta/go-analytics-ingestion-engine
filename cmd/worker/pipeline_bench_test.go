package main

// Compute-phase micro-benchmarks: the parse -> validate -> enrich path the
// worker runs for every event before any database I/O. These bound the
// single-core ceiling of the pipeline independently of Postgres.
//
//	go test ./cmd/worker/... -bench BenchmarkCompute -benchmem -benchtime=2s
//
// Results are recorded in benchmarks/BASELINE.md.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
)

func benchEvent() analytics.Event {
	event := analytics.Event{
		EventID:       "evt_benchmark",
		SiteID:        "site_1",
		VisitorID:     "visitor_1",
		SessionID:     "session_1",
		EventName:     "page_view",
		EventType:     "page",
		OccurredAt:    "2026-04-05T10:00:00Z",
		ReceivedAt:    "2026-04-05T10:00:01Z",
		PageURL:       "https://papertrails.dev/posts/go-analytics",
		PagePath:      "/posts/go-analytics",
		Referrer:      "https://google.com/search?q=go",
		UserAgent:     "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X)",
		IPAddress:     "203.0.113.10",
		SchemaVersion: 1,
	}
	return event
}

func BenchmarkComputeParseMessage(b *testing.B) {
	raw, err := json.Marshal(benchEvent())
	if err != nil {
		b.Fatalf("marshal: %v", err)
	}
	msg := queuedMessage{Raw: raw}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := parseMessage(msg); err != nil {
			b.Fatalf("parseMessage: %v", err)
		}
	}
}

func BenchmarkComputeValidateEvent(b *testing.B) {
	event := benchEvent()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := validateEvent(event); err != nil {
			b.Fatalf("validateEvent: %v", err)
		}
	}
}

func BenchmarkComputeEnrichEvent(b *testing.B) {
	event := benchEvent()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := enrichEvent(event, nil); err != nil {
			b.Fatalf("enrichEvent: %v", err)
		}
	}
}

func BenchmarkComputeFullPipeline(b *testing.B) {
	raw, err := json.Marshal(benchEvent())
	if err != nil {
		b.Fatalf("marshal: %v", err)
	}
	msg := queuedMessage{Raw: raw}
	now := time.Date(2026, 4, 5, 10, 0, 1, 0, time.UTC)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		envelope, err := parseMessage(msg)
		if err != nil {
			b.Fatalf("parseMessage: %v", err)
		}
		envelope.Event.ReceivedAt = "" // force Normalize to rebuild it
		if err := envelope.Event.Normalize(now, "203.0.113.10", envelope.Event.UserAgent, false); err != nil {
			b.Fatalf("Normalize: %v", err)
		}
		if err := validateEvent(envelope.Event); err != nil {
			b.Fatalf("validateEvent: %v", err)
		}
		if _, err := enrichEvent(envelope.Event, nil); err != nil {
			b.Fatalf("enrichEvent: %v", err)
		}
	}
}

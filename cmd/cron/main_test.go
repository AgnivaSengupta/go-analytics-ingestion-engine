package main

import (
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/rollups"
)

func TestAggregateBuildersIncludeCanonicalAggregates(t *testing.T) {
	names := rollups.BuilderNames(rollups.AggregateBuilders())
	expected := []string{
		"agg_site_hourly",
		"agg_site_daily",
		"agg_page_daily",
		"agg_source_daily",
		"agg_device_daily",
		"agg_geo_daily",
	}

	for _, want := range expected {
		found := false
		for _, got := range names {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected builder %s to be registered, got %v", want, names)
		}
	}
}

func TestReconciliationBuildersIncludeExpectedChecks(t *testing.T) {
	names := rollups.BuilderNames(rollups.ReconciliationBuilders())
	expected := []string{
		"reconcile_site_event_totals",
		"reconcile_session_totals",
		"reconcile_visitor_totals",
	}

	for _, want := range expected {
		found := false
		for _, got := range names {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected reconciliation builder %s to be registered, got %v", want, names)
		}
	}
}

func TestAggregateWorkWindowUsesMinAndMaxOccurredAt(t *testing.T) {
	items := []aggregateWorkItem{
		{ID: 1, OccurredAt: time.Date(2026, 4, 5, 10, 0, 0, 0, time.UTC)},
		{ID: 2, OccurredAt: time.Date(2026, 4, 5, 10, 45, 0, 0, time.UTC)},
		{ID: 3, OccurredAt: time.Date(2026, 4, 5, 11, 15, 0, 0, time.UTC)},
	}

	from, to := aggregateWorkWindow(items)
	if from.Format(time.RFC3339) != "2026-04-05T10:00:00Z" {
		t.Fatalf("expected min occurred_at window start, got %s", from.Format(time.RFC3339))
	}
	if to.Format(time.RFC3339) != "2026-04-05T11:15:01Z" {
		t.Fatalf("expected max occurred_at + 1s window end, got %s", to.Format(time.RFC3339))
	}
}

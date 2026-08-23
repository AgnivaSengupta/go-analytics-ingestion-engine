package main

import (
	"testing"
	"time"
)

func TestV2CronScheduleIntervals(t *testing.T) {
	now := time.Date(2026, 8, 23, 14, 0, 0, 0, time.UTC)

	// Session finalizer trailing window (trailing 2 hours to 30 min ago)
	sessionFrom := now.Add(-2 * time.Hour).UnixMicro()
	sessionTo := now.Add(-30 * time.Minute).UnixMicro()

	if sessionFrom >= sessionTo {
		t.Fatalf("sessionFrom (%d) must be before sessionTo (%d)", sessionFrom, sessionTo)
	}

	// Compactor 48h cutoff
	compactorCutoff := now.Add(-48 * time.Hour).UnixMicro()
	if compactorCutoff >= now.UnixMicro() {
		t.Fatalf("compactor cutoff (%d) must be in the past", compactorCutoff)
	}

	// Retention cutoff (30 days)
	retentionCutoff := now.Add(-30 * 24 * time.Hour)
	if !retentionCutoff.Before(now) {
		t.Fatalf("retention cutoff must be 30 days in the past")
	}
}

package main

// Worker pipeline integration test. Requires a live Postgres; skipped unless
// INTEGRATION_DB_DSN is set (CI provides it via a service container):
//
//	INTEGRATION_DB_DSN=postgres://postgres:postgres@localhost:5432/analytics?sslmode=disable \
//	  go test ./cmd/worker/... -run Integration -v
//
// Each run creates and drops a throwaway database so the tests never touch
// real data, applies all up-migrations, then drives processBatch end to end:
// parse -> validate -> enrich -> batched transactional writes.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func integrationPool(t testing.TB) *pgxpool.Pool {
	pool, _ := integrationPoolWithDSN(t)
	return pool
}

// integrationPoolWithDSN also returns the throwaway database's DSN, for
// tests that need their own connection (e.g. simulating a crashed process).
func integrationPoolWithDSN(t testing.TB) (*pgxpool.Pool, string) {
	t.Helper()

	dsn := os.Getenv("INTEGRATION_DB_DSN")
	if dsn == "" {
		t.Skip("INTEGRATION_DB_DSN not set; skipping integration test")
	}

	ctx := context.Background()

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	defer admin.Close(ctx)

	dbName := fmt.Sprintf("worker_it_%x", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %q`, dbName)); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		drop, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Logf("connect for drop: %v", err)
			return
		}
		defer drop.Close(context.Background())
		if _, err := drop.Exec(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS %q WITH (FORCE)`, dbName)); err != nil {
			t.Logf("drop database: %v", err)
		}
	})

	itDSN := rewriteDSNDatabase(t, dsn, dbName)
	pool, err := pgxpool.New(ctx, itDSN)
	if err != nil {
		t.Fatalf("connect pool: %v", err)
	}
	t.Cleanup(pool.Close)

	applyMigrations(t, ctx, pool)
	return pool, itDSN
}

func rewriteDSNDatabase(t testing.TB, dsn, dbName string) string {
	t.Helper()

	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	parsed.Path = "/" + dbName
	return parsed.String()
}

func applyMigrations(t testing.TB, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()

	files, err := filepath.Glob(filepath.Join("..", "..", "infra", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatalf("glob migrations: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no up-migrations found")
	}
	sort.Strings(files)

	for _, file := range files {
		sqlBytes, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read migration %s: %v", file, err)
		}
		if _, err := pool.Exec(ctx, string(sqlBytes)); err != nil {
			t.Fatalf("apply migration %s: %v", file, err)
		}
	}
}

func newValidEvent(t testing.TB, eventID, visitorID, sessionID, path string) analytics.Event {
	t.Helper()

	event := analytics.Event{
		EventID:    eventID,
		SiteID:     "site_it",
		VisitorID:  visitorID,
		SessionID:  sessionID,
		EventName:  "page_view",
		EventType:  "page",
		OccurredAt: "2026-04-05T10:00:00Z",
		PageURL:    "https://papertrails.dev" + path,
		PagePath:   path,
		Referrer:   "https://google.com/search?q=go",
		UserAgent:  "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X)",
		IPAddress:  "127.0.0.1",
	}
	if err := event.Normalize(time.Date(2026, 4, 5, 10, 0, 1, 0, time.UTC), "127.0.0.1", event.UserAgent, false); err != nil {
		t.Fatalf("normalize %s: %v", eventID, err)
	}
	return event
}

func marshalMessage(t testing.TB, event analytics.Event) queuedMessage {
	t.Helper()

	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return queuedMessage{Raw: raw}
}

func countRows(t testing.TB, ctx context.Context, pool *pgxpool.Pool, table string) int {
	t.Helper()

	var n int
	if err := pool.QueryRow(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestIntegrationProcessBatchWritesAndDeduplicates(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()

	batch := []queuedMessage{
		marshalMessage(t, newValidEvent(t, "evt_a", "visitor_1", "session_1", "/posts/go-analytics")),
		// Second event in the same session, later timestamp.
		func() queuedMessage {
			event := newValidEvent(t, "evt_b", "visitor_1", "session_1", "/posts/go-errors")
			event.OccurredAt = "2026-04-05T10:05:00Z"
			return marshalMessage(t, event)
		}(),
		marshalMessage(t, newValidEvent(t, "evt_c", "visitor_2", "session_2", "/about")),
		// Invalid event: relative page_url must be dead-lettered, not stored.
		func() queuedMessage {
			event := newValidEvent(t, "evt_bad", "visitor_3", "session_3", "/broken")
			event.PageURL = "not-absolute"
			return marshalMessage(t, event)
		}(),
	}

	// First pass: 3 valid events land, 1 is dead-lettered.
	processBatch(pool, batch, nil)

	if got := countRows(t, ctx, pool, "events"); got != 3 {
		t.Fatalf("expected 3 canonical events, got %d", got)
	}
	if got := countRows(t, ctx, pool, "visitors"); got != 2 {
		t.Fatalf("expected 2 visitors, got %d", got)
	}
	if got := countRows(t, ctx, pool, "sessions"); got != 2 {
		t.Fatalf("expected 2 sessions, got %d", got)
	}
	if got := countRows(t, ctx, pool, "aggregate_work_queue"); got != 3 {
		t.Fatalf("expected 3 aggregate work rows, got %d", got)
	}
	if got := countRows(t, ctx, pool, "raw_events"); got != 3 {
		t.Fatalf("expected 3 raw events, got %d", got)
	}
	if got := countRows(t, ctx, pool, "dead_letter_events"); got != 1 {
		t.Fatalf("expected 1 dead letter, got %d", got)
	}

	var deadReason string
	if err := pool.QueryRow(ctx, `SELECT failure_reason FROM dead_letter_events LIMIT 1`).Scan(&deadReason); err != nil {
		t.Fatalf("read dead letter reason: %v", err)
	}
	if !strings.HasPrefix(deadReason, "validation_failed:") {
		t.Fatalf("expected validation_failed reason, got %q", deadReason)
	}

	// Session with two events must carry the later event's timestamp as ended_at.
	var endedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT ended_at FROM sessions WHERE session_id = 'session_1'`).Scan(&endedAt); err != nil {
		t.Fatalf("read session ended_at: %v", err)
	}
	// Compare instants in UTC: pgx returns timestamptz in the connection's
	// timezone, which need not be UTC on every machine.
	if want := "2026-04-05T10:05:00Z"; endedAt.UTC().Format(time.RFC3339) != want {
		t.Fatalf("expected session ended_at %s (GREATEST of events), got %s", want, endedAt.UTC().Format(time.RFC3339))
	}

	// Replay the identical batch: the idempotency gate must keep EVERY table
	// flat, raw_events included — a redelivered committed batch writes zero
	// rows anywhere. Only dead_letter_events may grow (poison events are
	// dead-lettered again; no uniqueness there until Phase 1.5).
	processBatch(pool, batch, nil)

	if got := countRows(t, ctx, pool, "events"); got != 3 {
		t.Fatalf("after replay: expected 3 canonical events (dedup), got %d", got)
	}
	if got := countRows(t, ctx, pool, "raw_events"); got != 3 {
		t.Fatalf("after replay: expected 3 raw events (gate blocks derivation), got %d", got)
	}
	if got := countRows(t, ctx, pool, "visitors"); got != 2 {
		t.Fatalf("after replay: expected 2 visitors, got %d", got)
	}
	if got := countRows(t, ctx, pool, "sessions"); got != 2 {
		t.Fatalf("after replay: expected 2 sessions, got %d", got)
	}
	if got := countRows(t, ctx, pool, "aggregate_work_queue"); got != 3 {
		t.Fatalf("after replay: expected 3 aggregate work rows, got %d", got)
	}
}

func TestIntegrationProcessBatchDeadLettersUnparseableMessages(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()

	batch := []queuedMessage{
		{Raw: []byte("{not-json")},
		marshalMessage(t, newValidEvent(t, "evt_ok", "visitor_1", "session_1", "/ok")),
	}

	processBatch(pool, batch, nil)

	if got := countRows(t, ctx, pool, "events"); got != 1 {
		t.Fatalf("expected 1 canonical event, got %d", got)
	}
	if got := countRows(t, ctx, pool, "dead_letter_events"); got != 1 {
		t.Fatalf("expected 1 dead letter, got %d", got)
	}

	var deadReason string
	if err := pool.QueryRow(ctx, `SELECT failure_reason FROM dead_letter_events LIMIT 1`).Scan(&deadReason); err != nil {
		t.Fatalf("read dead letter reason: %v", err)
	}
	if !strings.HasPrefix(deadReason, "parse_failed:") {
		t.Fatalf("expected parse_failed reason, got %q", deadReason)
	}
}

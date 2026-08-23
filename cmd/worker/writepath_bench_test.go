package main

// PostgreSQL write-path microbenchmarks (plan 1.13). Three strategies write
// the SAME logical work — a 500-event batch through the idempotency gate
// plus all four derived tables — against the same schema, indexes, and
// durability settings:
//
//	A. BenchmarkWritePathCurrent   — the current per-event pipeline
//	                                 (executeBatch: gate + 4 derives per
//	                                 event, ~2501 statements per batch)
//	B. BenchmarkWritePathMultiRow  — 6 statements per batch using unnest()
//	                                 parallel-array multi-row writes
//	C. BenchmarkWritePathCopy      — pgx COPY into a staging table, then
//	                                 one INSERT..SELECT gate + unnest
//	                                 derives
//
// Requires a live Postgres (skipped unless INTEGRATION_DB_DSN is set); run:
//
//	INTEGRATION_DB_DSN=... go test ./cmd/worker/ -run '^$' \
//	  -bench BenchmarkWritePath -benchtime 20x -count 1
//
// Results are recorded in benchmarks/WRITEPATH.md and feed Phase 3.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const benchEvents = 500

func benchEnvelopes(b *testing.B, strategy string, iter int) []eventEnvelope {
	b.Helper()

	envelopes := make([]eventEnvelope, benchEvents)
	for i := 0; i < benchEvents; i++ {
		// Visitor/session identities are unique per event so every strategy
		// writes the same high-cardinality row mix without intra-batch
		// upsert collisions (SQLSTATE 21000), which no strategy handles
		// today — aggregation arrives in Phase 3.
		event := newValidEvent(b,
			fmt.Sprintf("evt_wp_%s_%d_%d", strategy, iter, i),
			fmt.Sprintf("visitor_%d", i),
			fmt.Sprintf("session_%d", i),
			fmt.Sprintf("/wp/%d", i%25))
		raw, err := json.Marshal(event)
		if err != nil {
			b.Fatalf("marshal: %v", err)
		}
		envelopes[i] = eventEnvelope{Event: event, Raw: raw}
	}
	return envelopes
}

func reportWritePath(b *testing.B, events int, elapsed time.Duration, wal float64) {
	b.Helper()
	b.ReportMetric(float64(events)/elapsed.Seconds(), "events/s")
	b.ReportMetric(float64(b.N)/elapsed.Seconds(), "batches/s")
	b.ReportMetric(float64(elapsed.Microseconds())/float64(b.N), "us/batch")
	if wal > 0 {
		b.ReportMetric(wal/float64(b.N), "wal-bytes/batch")
	}
}

func walPosition(ctx context.Context, db *pgxpool.Pool) float64 {
	var wal float64
	_ = db.QueryRow(ctx, `SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')`).Scan(&wal)
	return wal
}

func BenchmarkWritePathCurrent(b *testing.B) {
	pool := integrationPool(b)
	ctx := context.Background()

	walStart := walPosition(ctx, pool)
	start := time.Now()
	for i := 0; i < b.N; i++ {
		if _, err := executeBatch(ctx, pool, benchEnvelopes(b, "cur", i)); err != nil {
			b.Fatalf("executeBatch: %v", err)
		}
	}
	reportWritePath(b, benchEvents*b.N, time.Since(start), walPosition(ctx, pool)-walStart)
}

// multiRowGateSQL + multiRowDeriveSQL write the same logical work as
// executeBatch but as 6 unnest-driven multi-row statements.
const multiRowGateSQL = `
	INSERT INTO events (event_id, site_id, visitor_id, session_id, event_name, event_type, occurred_at, received_at, page_url, page_path, referrer, user_agent, ip_address, schema_version, properties, context)
	SELECT * FROM unnest(
		$1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[],
		$7::timestamptz[], $8::timestamptz[], $9::text[], $10::text[], $11::text[], $12::text[],
		$13::inet[], $14::int[], $15::jsonb[], $16::jsonb[])
	ON CONFLICT (site_id, event_id) DO NOTHING
`

const multiRowDeriveSQL = `
	INSERT INTO raw_events (site_id, event_id, received_at, payload, source_type, request_ip, user_agent)
	SELECT * FROM unnest($1::text[], $2::text[], $3::timestamptz[], $4::jsonb[], $5::text[], $6::inet[], $7::text[])
`

const multiRowVisitorsSQL = `
	INSERT INTO visitors (site_id, visitor_id, first_seen_at, last_seen_at, first_referrer, last_referrer, first_page_url, last_page_url)
	SELECT site_id, visitor_id, ts, ts, ref, ref, url, url FROM unnest($1::text[], $2::text[], $3::timestamptz[], $4::text[], $5::text[]) AS t(site_id, visitor_id, ts, ref, url)
	ON CONFLICT (site_id, visitor_id) DO UPDATE SET
		last_seen_at = GREATEST(visitors.last_seen_at, EXCLUDED.last_seen_at),
		last_referrer = COALESCE(EXCLUDED.last_referrer, visitors.last_referrer),
		last_page_url = COALESCE(EXCLUDED.last_page_url, visitors.last_page_url),
		updated_at = NOW()
`

const multiRowSessionsSQL = `
	INSERT INTO sessions (site_id, session_id, visitor_id, started_at, ended_at, landing_page_url, landing_page_path, landing_referrer, device_type, os_name, geo_country, source, medium, campaign)
	SELECT site_id, session_id, visitor_id, ts, ts, url, path, ref, dev, os, geo, src, med, camp
	FROM unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[], $5::text[], $6::text[], $7::text[], $8::text[], $9::text[], $10::text[], $11::text[], $12::text[], $13::text[])
	AS t(site_id, session_id, visitor_id, ts, url, path, ref, dev, os, geo, src, med, camp)
	ON CONFLICT (site_id, session_id) DO UPDATE SET
		ended_at = GREATEST(sessions.ended_at, EXCLUDED.ended_at),
		visitor_id = EXCLUDED.visitor_id,
		device_type = COALESCE(sessions.device_type, EXCLUDED.device_type),
		os_name = COALESCE(sessions.os_name, EXCLUDED.os_name),
		geo_country = COALESCE(sessions.geo_country, EXCLUDED.geo_country),
		source = COALESCE(sessions.source, EXCLUDED.source),
		medium = COALESCE(sessions.medium, EXCLUDED.medium),
		campaign = COALESCE(sessions.campaign, EXCLUDED.campaign),
		updated_at = NOW()
`

func multiRowWrite(ctx context.Context, tx pgx.Tx, envelopes []eventEnvelope) error {
	n := len(envelopes)

	ids := make([]string, n)
	sites := make([]string, n)
	visitors := make([]string, n)
	sessions := make([]string, n)
	names := make([]string, n)
	types := make([]string, n)
	occurred := make([]time.Time, n)
	received := make([]time.Time, n)
	urls := make([]string, n)
	paths := make([]string, n)
	referrers := make([]string, n)
	agents := make([]string, n)
	schemaVers := make([]int, n)
	props := make([]string, n)
	contexts := make([]string, n)
	rawPayloads := make([]string, n)
	srcTypes := make([]string, n)
	devices := make([]string, n)
	oses := make([]string, n)
	geos := make([]string, n)
	sources := make([]string, n)
	mediums := make([]string, n)
	campaigns := make([]string, n)

	for i, env := range envelopes {
		e := env.Event
		ids[i] = e.EventID
		sites[i] = e.SiteID
		visitors[i] = e.VisitorID
		sessions[i] = e.SessionID
		names[i] = e.EventName
		types[i] = e.EventType
		occurred[i], _ = e.OccurredAtTime()
		received[i], _ = e.ReceivedAtTime()
		urls[i] = e.PageURL
		paths[i] = e.PagePath
		referrers[i] = e.Referrer
		agents[i] = e.UserAgent
		schemaVers[i] = e.SchemaVersion
		props[i] = "{}"
		contexts[i] = "{}"
		rawPayloads[i] = string(env.Raw)
		srcTypes[i] = "browser"
		devices[i] = "desktop"
		oses[i] = "Unknown"
		geos[i] = "Local"
		sources[i] = "direct"
		mediums[i] = "none"
		campaigns[i] = ""
	}

	if _, err := tx.Exec(ctx, multiRowGateSQL,
		ids, sites, visitors, sessions, names, types, occurred, received,
		urls, paths, referrers, agents, nil, schemaVers, props, contexts); err != nil {
		return fmt.Errorf("gate: %w", err)
	}
	if _, err := tx.Exec(ctx, multiRowDeriveSQL,
		sites, ids, received, rawPayloads, srcTypes, nil, agents); err != nil {
		return fmt.Errorf("raw: %w", err)
	}
	if _, err := tx.Exec(ctx, multiRowVisitorsSQL,
		sites, visitors, occurred, referrers, urls); err != nil {
		return fmt.Errorf("visitors: %w", err)
	}
	if _, err := tx.Exec(ctx, multiRowSessionsSQL,
		sites, sessions, visitors, occurred, urls, paths, referrers,
		devices, oses, geos, sources, mediums, campaigns); err != nil {
		return fmt.Errorf("sessions: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO aggregate_work_queue (site_id, event_id, occurred_at, status)
		SELECT site_id, event_id, ts, 'pending' FROM unnest($1::text[], $2::text[], $3::timestamptz[]) AS t(site_id, event_id, ts)
		ON CONFLICT (site_id, event_id) DO NOTHING
	`, sites, ids, occurred); err != nil {
		return fmt.Errorf("agg: %w", err)
	}
	return nil
}

func BenchmarkWritePathMultiRow(b *testing.B) {
	pool := integrationPool(b)
	ctx := context.Background()

	walStart := walPosition(ctx, pool)
	start := time.Now()
	for i := 0; i < b.N; i++ {
		tx, err := pool.Begin(ctx)
		if err != nil {
			b.Fatalf("begin: %v", err)
		}
		if err := multiRowWrite(ctx, tx, benchEnvelopes(b, "mr", i)); err != nil {
			_ = tx.Rollback(ctx)
			b.Fatalf("multi-row write: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			b.Fatalf("commit: %v", err)
		}
	}
	reportWritePath(b, benchEvents*b.N, time.Since(start), walPosition(ctx, pool)-walStart)
}

func BenchmarkWritePathCopy(b *testing.B) {
	pool := integrationPool(b)
	ctx := context.Background()

	// A dedicated connection holds the staging temp table for the whole
	// benchmark, mirroring the single-writer worker holding one session.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		b.Fatalf("acquire: %v", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `
		CREATE TEMP TABLE stage_events (
			event_id TEXT, site_id TEXT, visitor_id TEXT, session_id TEXT,
			event_name TEXT, event_type TEXT, occurred_at TIMESTAMPTZ, received_at TIMESTAMPTZ,
			page_url TEXT, page_path TEXT, referrer TEXT, user_agent TEXT,
			schema_version INT, properties TEXT, context TEXT, payload TEXT
		) ON COMMIT DELETE ROWS
	`); err != nil {
		b.Fatalf("create stage: %v", err)
	}

	walStart := walPosition(ctx, pool)
	start := time.Now()
	for i := 0; i < b.N; i++ {
		envelopes := benchEnvelopes(b, "copy", i)
		rows := make([][]any, len(envelopes))
		for j, env := range envelopes {
			e := env.Event
			occurredAt, _ := e.OccurredAtTime()
			receivedAt, _ := e.ReceivedAtTime()
			rows[j] = []any{e.EventID, e.SiteID, e.VisitorID, e.SessionID,
				e.EventName, e.EventType, occurredAt, receivedAt,
				e.PageURL, e.PagePath, e.Referrer, e.UserAgent,
				e.SchemaVersion, "{}", "{}", string(env.Raw)}
		}

		tx, err := conn.Begin(ctx)
		if err != nil {
			b.Fatalf("begin: %v", err)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"stage_events"},
			[]string{"event_id", "site_id", "visitor_id", "session_id", "event_name", "event_type",
				"occurred_at", "received_at", "page_url", "page_path", "referrer", "user_agent",
				"schema_version", "properties", "context", "payload"},
			pgx.CopyFromRows(rows)); err != nil {
			_ = tx.Rollback(ctx)
			b.Fatalf("copy: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO events (event_id, site_id, visitor_id, session_id, event_name, event_type, occurred_at, received_at, page_url, page_path, referrer, user_agent, schema_version, properties, context)
			SELECT event_id, site_id, visitor_id, session_id, event_name, event_type, occurred_at, received_at, page_url, page_path, referrer, user_agent, schema_version, properties::jsonb, context::jsonb
			FROM stage_events
			ON CONFLICT (site_id, event_id) DO NOTHING
		`); err != nil {
			_ = tx.Rollback(ctx)
			b.Fatalf("gate: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO raw_events (site_id, event_id, received_at, payload, source_type, user_agent)
			SELECT site_id, event_id, received_at, payload::jsonb, 'browser', user_agent FROM stage_events
		`); err != nil {
			_ = tx.Rollback(ctx)
			b.Fatalf("raw: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO visitors (site_id, visitor_id, first_seen_at, last_seen_at, first_page_url, last_page_url)
			SELECT site_id, visitor_id, occurred_at, occurred_at, page_url, page_url FROM stage_events
			ON CONFLICT (site_id, visitor_id) DO UPDATE SET
				last_seen_at = GREATEST(visitors.last_seen_at, EXCLUDED.last_seen_at),
				last_page_url = COALESCE(EXCLUDED.last_page_url, visitors.last_page_url),
				updated_at = NOW()
		`); err != nil {
			_ = tx.Rollback(ctx)
			b.Fatalf("visitors: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO sessions (site_id, session_id, visitor_id, started_at, ended_at, landing_page_url, landing_page_path, landing_referrer)
			SELECT site_id, session_id, visitor_id, occurred_at, occurred_at, page_url, page_path, referrer FROM stage_events
			ON CONFLICT (site_id, session_id) DO UPDATE SET
				ended_at = GREATEST(sessions.ended_at, EXCLUDED.ended_at),
				visitor_id = EXCLUDED.visitor_id,
				updated_at = NOW()
		`); err != nil {
			_ = tx.Rollback(ctx)
			b.Fatalf("sessions: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO aggregate_work_queue (site_id, event_id, occurred_at, status)
			SELECT site_id, event_id, occurred_at, 'pending' FROM stage_events
			ON CONFLICT (site_id, event_id) DO NOTHING
		`); err != nil {
			_ = tx.Rollback(ctx)
			b.Fatalf("agg: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			b.Fatalf("commit: %v", err)
		}
	}
	reportWritePath(b, benchEvents*b.N, time.Since(start), walPosition(ctx, pool)-walStart)
}

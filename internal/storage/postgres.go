package storage

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/sketch"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresWriter implements Writer with the V2 pipeline (plan 3.7), one
// transaction per batch:
//
//	COPY → gate (ON CONFLICT DO NOTHING .. RETURNING) → in-memory reduce
//	→ sorted session upserts → lock/read/merge/upsert aggregates → COMMIT
//
// Aggregate merges are serialized by per-key xact-scoped advisory locks
// taken in sorted order: two concurrent batches merging into the same
// aggregate row would otherwise lose one HLL merge (visitor undercount),
// and sorted acquisition order prevents lock-order deadlocks.
type PostgresWriter struct {
	pool        *pgxpool.Pool
	sessionMode SessionMode
	cache       *sessionCache
}

// SessionMode selects where session state is maintained (plan 3.8):
// sync keeps session upserts inside the ingestion transaction, coalesced
// by the in-writer LRU; deferred skips them entirely and sessions are
// materialized from events_v2 by FinalizeSessions (the session worker).
type SessionMode int

const (
	SessionSync SessionMode = iota
	SessionDeferred
)

type WriterOption func(*PostgresWriter)

// WithSessionMode overrides how sessions are maintained.
func WithSessionMode(m SessionMode) WriterOption {
	return func(w *PostgresWriter) { w.sessionMode = m }
}

// WithSessionCache tunes the LRU (entries, flush TTL). Zero values keep
// the defaults.
func WithSessionCache(maxEntries int, flushTTL time.Duration) WriterOption {
	return func(w *PostgresWriter) {
		if w.cache == nil {
			w.cache = newSessionCache(maxEntries, flushTTL)
			return
		}
		w.cache.max = maxEntries
		w.cache.flushTTL = flushTTL
	}
}

func NewPostgresWriter(pool *pgxpool.Pool, opts ...WriterOption) *PostgresWriter {
	w := &PostgresWriter{pool: pool, sessionMode: SessionSync,
		cache: newSessionCache(defaultSessionCacheSize, defaultSessionFlushTTL)}
	for _, opt := range opts {
		opt(w)
	}
	if w.sessionMode == SessionDeferred {
		w.cache = nil
	}
	return w
}

func hourBucket(ts int64) int64 { return ts / 3_600_000_000 * 3_600_000_000 }

func dayBucket(ts int64) int64 { return ts / 86_400_000_000 * 86_400_000_000 }

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func jsonProps(p []byte) any {
	if len(p) == 0 {
		return nil
	}
	return p
}

func (w *PostgresWriter) WriteBatch(ctx context.Context, events []Event) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}

	conn, err := w.pool.Acquire(ctx)
	if err != nil {
		return 0, fmt.Errorf("v2 acquire: %w", err)
	}
	defer conn.Release()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("v2 begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`CREATE TEMP TABLE stage_v2 ON COMMIT DROP AS SELECT * FROM events_v2 WITH NO DATA`); err != nil {
		return 0, fmt.Errorf("v2 stage: %w", err)
	}

	rows := make([][]any, len(events))
	for i, e := range events {
		rows[i] = []any{e.SiteID, e.EventID, e.Name, e.Host, e.Path, nullStr(e.Title),
			nullStr(e.RefHost), e.Source, e.Medium, nullStr(e.Campaign), nullStr(e.Country),
			e.OS, e.Browser, e.Device, e.Visitor, e.Session, jsonProps(e.Props),
			e.OccurredAt, e.ReceivedAt, 2}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"stage_v2"}, []string{
		"site_id", "event_id", "name", "host", "path", "title", "ref_host",
		"source", "medium", "campaign", "country", "os", "browser", "device",
		"visitor", "session", "props", "occurred_at", "received_at", "schema_ver",
	}, pgx.CopyFromRows(rows)); err != nil {
		return 0, fmt.Errorf("v2 copy: %w", err)
	}

	// IDEMPOTENCY GATE: only newly admitted rows are returned, and only
	// they feed every derived write below. Replaying a committed batch
	// admits zero rows and derives zero aggregates — including HLL.
	gate, err := tx.Query(ctx, `
		INSERT INTO events_v2 (site_id, event_id, name, host, path, title, ref_host,
			source, medium, campaign, country, os, browser, device, visitor, session,
			props, occurred_at, received_at, schema_ver)
		SELECT site_id, event_id, name, host, path, title, ref_host, source, medium,
			campaign, country, os, browser, device, visitor, session, props,
			occurred_at, received_at, schema_ver
		FROM stage_v2
		ON CONFLICT (site_id, event_id) DO NOTHING
		RETURNING site_id, event_id, name, path, source, medium, campaign, country,
			os, browser, device, visitor, session, occurred_at
	`)
	if err != nil {
		return 0, fmt.Errorf("v2 gate: %w", err)
	}

	var admitted []Event
	for gate.Next() {
		var e Event
		var campaign, country *string
		if err := gate.Scan(&e.SiteID, &e.EventID, &e.Name, &e.Path, &e.Source, &e.Medium,
			&campaign, &country, &e.OS, &e.Browser, &e.Device, &e.Visitor, &e.Session,
			&e.OccurredAt); err != nil {
			gate.Close()
			return 0, fmt.Errorf("v2 gate scan: %w", err)
		}
		if campaign != nil {
			e.Campaign = *campaign
		}
		if country != nil {
			e.Country = *country
		}
		admitted = append(admitted, e)
	}
	gate.Close()
	if err := gate.Err(); err != nil {
		return 0, fmt.Errorf("v2 gate iter: %w", err)
	}

	if len(admitted) == 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, fmt.Errorf("v2 no-op commit: %w", err)
		}
		return 0, nil
	}

	if w.sessionMode == SessionSync {
		if err := writeSessions(ctx, tx, admitted, w.cache); err != nil {
			return 0, err
		}
	}
	if err := writeAggregates(ctx, tx, admitted); err != nil {
		return 0, err
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("v2 commit: %w", err)
	}
	return len(admitted), nil
}

// writeSessions upserts the batch's session state through the LRU's
// flush plan: fresh sessions and TTL-expired/evicted deltas become DB
// upserts (key-sorted for deterministic lock ordering); deltas for
// recently flushed sessions coalesce in the writer and flush later.
func writeSessions(ctx context.Context, tx pgx.Tx, admitted []Event, cache *sessionCache) error {
	flushes := cache.plan(batchSessions(admitted))
	if len(flushes) == 0 {
		return nil
	}

	n := len(flushes)
	sites := make([]string, n)
	sids := make([]string, n)
	visitors := make([]string, n)
	starts := make([]int64, n)
	ends := make([]int64, n)
	counts := make([]int, n)
	entries := make([]string, n)
	exits := make([]string, n)
	for i, d := range flushes {
		sites[i], sids[i], visitors[i] = d.site, d.session, d.visitor
		starts[i], ends[i], counts[i] = d.minTS, d.maxTS, d.count
		entries[i], exits[i] = d.entry, d.exit
	}

	_, err := tx.Exec(ctx, `
		INSERT INTO sessions_v2 (site_id, session_id, visitor, started_at, ended_at, events, entry_path, exit_path, is_bounce)
		SELECT site_id, sid, visitor, st, en, cnt, entry, exit, cnt = 1
		FROM unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::bigint[], $6::int[], $7::text[], $8::text[])
			AS t(site_id, sid, visitor, st, en, cnt, entry, exit)
		ON CONFLICT (site_id, session_id) DO UPDATE SET
			ended_at = GREATEST(sessions_v2.ended_at, EXCLUDED.ended_at),
			events = sessions_v2.events + EXCLUDED.events,
			exit_path = EXCLUDED.exit_path,
			is_bounce = (sessions_v2.events + EXCLUDED.events) = 1
	`, sites, sids, visitors, starts, ends, counts, entries, exits)
	if err != nil {
		return fmt.Errorf("v2 sessions: %w", err)
	}
	return nil
}

// tableSpec describes one aggregate dimension table pair.
type tableSpec struct {
	hourly, daily string
	dimCols       []string // dimension column names; empty = site grain
	siteGrain     bool
	buildKey      func(e Event, bucket int64) (key string, dims []string)
	skip          func(e Event) bool
}

var tableSpecs = []tableSpec{
	{hourly: "agg2_site_hourly", daily: "agg2_site_daily", siteGrain: true,
		buildKey: func(e Event, b int64) (string, []string) { return e.SiteID + "|" + fmt.Sprint(b), nil }},
	{hourly: "agg2_pages_hourly", daily: "agg2_pages_daily", dimCols: []string{"path"},
		buildKey: func(e Event, b int64) (string, []string) {
			return e.SiteID + "|" + fmt.Sprint(b) + "|" + e.Path, []string{e.Path}
		}},
	{hourly: "agg2_sources_hourly", daily: "agg2_sources_daily", dimCols: []string{"source", "medium", "campaign"},
		buildKey: func(e Event, b int64) (string, []string) {
			return e.SiteID + "|" + fmt.Sprint(b) + "|" + e.Source + "|" + e.Medium + "|" + e.Campaign,
				[]string{e.Source, e.Medium, e.Campaign}
		}},
	{hourly: "agg2_geo_hourly", daily: "agg2_geo_daily", dimCols: []string{"country"},
		buildKey: func(e Event, b int64) (string, []string) {
			return e.SiteID + "|" + fmt.Sprint(b) + "|" + e.Country, []string{e.Country}
		},
		skip: func(e Event) bool { return e.Country == "" }},
	{hourly: "agg2_devices_hourly", daily: "agg2_devices_daily", dimCols: []string{"browser", "os", "device"},
		buildKey: func(e Event, b int64) (string, []string) {
			return e.SiteID + "|" + fmt.Sprint(b) + "|" + e.Browser + "|" + e.OS + "|" + e.Device,
				[]string{e.Browser, e.OS, e.Device}
		}},
}

type aggDelta struct {
	site                        string
	bucket                      int64
	dims                        []string
	views, events               int64
	sessions, bounces, duration int64
	visitors                    *sketch.HyperLogLog
}

// writeAggregates maintains the aggregate tier at both hourly and daily grains
// synchronously within the ingestion transaction:
//
//	events_v2 ──┬──► agg2_*_hourly (48-hour high-resolution tier)
//	            └──► agg2_*_daily  (permanent compacted tier)
//
// Because the daily tier receives every batch's deltas and merges visitors HLL
// sketches at write time, the daily tables are 100% complete and up-to-date in
// real time. Asynchronous hourly-to-daily compaction is therefore unnecessary,
// and the cron compactor's only job is to prune agg2_*_hourly rows > 48h.
func writeAggregates(ctx context.Context, tx pgx.Tx, admitted []Event) error {
	sessionEvents := map[string]int{}
	for _, e := range admitted {
		sessionEvents[e.SiteID+"|"+e.Session]++
	}

	for _, spec := range tableSpecs {
		for _, table := range []string{spec.hourly, spec.daily} {
			grainCol := "hour"
			bucketFunc := hourBucket
			if table == spec.daily {
				grainCol = "day"
				bucketFunc = dayBucket
			}

			deltas := map[string]*aggDelta{}
			get := func(e Event, bucket int64) *aggDelta {
				key, dims := spec.buildKey(e, bucket)
				d, ok := deltas[key]
				if !ok {
					d = &aggDelta{site: e.SiteID, bucket: bucket, dims: dims, visitors: sketch.New()}
					deltas[key] = d
				}
				return d
			}

			for _, e := range admitted {
				if spec.skip != nil && spec.skip(e) {
					continue
				}
				d := get(e, bucketFunc(e.OccurredAt))
				d.events++
				if e.IsPageview() {
					d.views++
				}
				d.visitors.Add(sketch.Hash64(e.SiteID + "|" + e.Visitor))
			}

			if spec.siteGrain {
				// Session starts and bounces, once per session per batch.
				started := map[string]bool{}
				for _, e := range admitted {
					sk := e.SiteID + "|" + e.Session
					if !started[sk] {
						started[sk] = true
						d := get(e, bucketFunc(e.OccurredAt))
						d.sessions++
						if sessionEvents[sk] == 1 {
							d.bounces++
						}
					}
				}
			}

			if err := mergeAggGrain(ctx, tx, table, grainCol, spec, deltas); err != nil {
				return err
			}
		}
	}
	return nil
}

// mergeAggGrain writes one table's grain deltas: advisory lock (sorted) →
// read existing sketches → merge in Go → single sorted upsert.
func mergeAggGrain(ctx context.Context, tx pgx.Tx, table, grainCol string, spec tableSpec, deltas map[string]*aggDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	keys := make([]string, 0, len(deltas))
	for k := range deltas {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	n := len(keys)
	sites := make([]string, n)
	buckets := make([]int64, n)
	views := make([]int64, n)
	events := make([]int64, n)
	sessions := make([]int64, n)
	bounces := make([]int64, n)
	duration := make([]int64, n)
	hlls := make([][]byte, n)
	dims := make([][]string, n)

	lockKeys := make([]int64, n)
	for i, k := range keys {
		d := deltas[k]
		sites[i] = d.site
		buckets[i] = d.bucket
		views[i], events[i] = d.views, d.events
		sessions[i], bounces[i], duration[i] = d.sessions, d.bounces, d.duration
		dims[i] = d.dims
		lockKeys[i] = int64(sketch.Hash64(table + "|" + k))
	}

	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(l) FROM unnest($1::bigint[]) AS t(l)`, lockKeys); err != nil {
		return fmt.Errorf("v2 agg lock %s: %w", table, err)
	}

	// Read existing sketches so the merge happens in Go.
	existing, err := readExistingSketches(ctx, tx, table, grainCol, spec, keys, sites, buckets, dims)
	if err != nil {
		return err
	}
	for i, k := range keys {
		merged := deltas[k].visitors
		if prev, ok := existing[k]; ok {
			merged = prev.Merged(deltas[k].visitors)
		}
		b, err := merged.MarshalBinary()
		if err != nil {
			return fmt.Errorf("v2 agg marshal: %w", err)
		}
		hlls[i] = b
	}

	if err := execAggUpsert(ctx, tx, table, grainCol, spec, sites, buckets, dims,
		views, events, sessions, bounces, duration, hlls); err != nil {
		return err
	}
	return nil
}

func readExistingSketches(ctx context.Context, tx pgx.Tx, table, grainCol string,
	spec tableSpec, keys []string, sites []string, buckets []int64, dims [][]string) (map[string]*sketch.HyperLogLog, error) {

	unnestCols := "sid, bucket"
	join := "t.site_id = k.sid AND t." + grainCol + " = k.bucket"
	unnest := "$1::text[], $2::bigint[]"
	args := []any{sites, buckets}
	for i, col := range spec.dimCols {
		arr := make([]string, len(keys))
		for j := range keys {
			if i < len(dims[j]) {
				arr[j] = dims[j][i]
			}
		}
		unnestCols += fmt.Sprintf(", dim%d", i+1)
		join += fmt.Sprintf(" AND t.%s = k.dim%d", col, i+1)
		unnest += fmt.Sprintf(", $%d::text[]", i+3)
		args = append(args, arr)
	}

	query := fmt.Sprintf(`SELECT k.ord, t.visitors_hll
		FROM unnest(%s) WITH ORDINALITY AS k(%s, ord)
		JOIN %s t ON %s`, unnest, unnestCols, table, join)

	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("v2 agg read %s: %w", table, err)
	}
	defer rows.Close()

	out := make(map[string]*sketch.HyperLogLog, len(keys))
	for rows.Next() {
		var ord int
		var raw []byte
		if err := rows.Scan(&ord, &raw); err != nil {
			return nil, fmt.Errorf("v2 agg read scan: %w", err)
		}
		var h sketch.HyperLogLog
		if err := h.UnmarshalBinary(raw); err != nil {
			return nil, fmt.Errorf("v2 agg read unmarshal: %w", err)
		}
		out[keys[ord-1]] = &h
	}
	return out, rows.Err()
}

func execAggUpsert(ctx context.Context, tx pgx.Tx, table, grainCol string, spec tableSpec,
	sites []string, buckets []int64, dims [][]string,
	views, events, sessions, bounces, duration []int64, hlls [][]byte) error {

	dimColsSQL := ""
	dimSelectSQL := ""
	args := []any{sites, buckets}
	for i, col := range spec.dimCols {
		dimColsSQL += ", " + col
		dimSelectSQL += fmt.Sprintf(", dim%d", i+1)
		arr := make([]string, len(sites))
		for j := range sites {
			if i < len(dims[j]) {
				arr[j] = dims[j][i]
			}
		}
		args = append(args, arr)
	}

	args = append(args, views, events)
	if spec.siteGrain {
		args = append(args, sessions, bounces, duration)
	}
	args = append(args, hlls)

	unnest := unnestPlaceholders(spec)

	colsList := "sid, bucket" + dimSelectSQL + ", v, e"
	if spec.siteGrain {
		colsList += ", sess, bnc, dur"
	}
	colsList += ", hll"

	updateSQL := fmt.Sprintf(`views = %s.views + EXCLUDED.views,
			events = %s.events + EXCLUDED.events,
			visitors_hll = EXCLUDED.visitors_hll`, table, table)
	if spec.siteGrain {
		updateSQL += fmt.Sprintf(`, sessions = %s.sessions + EXCLUDED.sessions,
			bounces = %s.bounces + EXCLUDED.bounces,
			duration_us = %s.duration_us + EXCLUDED.duration_us`, table, table, table)
	}

	insertCols := "site_id, " + grainCol + dimColsSQL
	selectExprs := "sid, bucket" + dimSelectSQL
	if spec.siteGrain {
		insertCols += ", views, events, sessions, bounces, duration_us, visitors_hll"
		selectExprs += ", v, e, sess, bnc, dur, hll"
	} else {
		insertCols += ", views, events, visitors_hll"
		selectExprs += ", v, e, hll"
	}

	q := fmt.Sprintf(`
		INSERT INTO %s (%s)
		SELECT %s
		FROM unnest(%s) AS t(%s)
		ON CONFLICT (site_id, %s%s) DO UPDATE SET %s
	`, table, insertCols, selectExprs, unnest, colsList, grainCol, dimConflict(spec), updateSQL)

	if _, err := tx.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("v2 agg upsert %s: %w", table, err)
	}
	return nil
}

func dimConflict(spec tableSpec) string {
	s := ""
	for _, col := range spec.dimCols {
		s += ", " + col
	}
	return s
}

// unnestPlaceholders builds "$1::text[], $2::bigint[], ..." in exact
// argument order: site, bucket, dims, views, events, [site grain ×3], hll.
func unnestPlaceholders(spec tableSpec) string {
	types := []string{"text[]", "bigint[]"}
	for range spec.dimCols {
		types = append(types, "text[]")
	}
	types = append(types, "bigint[]", "bigint[]")
	if spec.siteGrain {
		types = append(types, "bigint[]", "bigint[]", "bigint[]")
	}
	types = append(types, "bytea[]")

	parts := make([]string, len(types))
	for i, t := range types {
		parts[i] = fmt.Sprintf("$%d::%s", i+1, t)
	}
	return joinComma(parts)
}

func joinComma(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ", "
		}
		out += p
	}
	return out
}

// FinalizeSessions materializes session state for a time window from the
// events_v2 facts (the deferred session worker, plan 3.8/3.15). It is
// fully idempotent — recomputing a window produces the same rows — and it
// repairs any session state lost to LRU coalescing at crash time. Bounds
// are unix micro; the window is [from, to).
func (w *PostgresWriter) FinalizeSessions(ctx context.Context, from, to int64) (int64, error) {
	tag, err := w.pool.Exec(ctx, `
		INSERT INTO sessions_v2 (site_id, session_id, visitor, started_at, ended_at, events, entry_path, exit_path, is_bounce)
		SELECT site_id, session, visitor,
		       MIN(occurred_at), MAX(occurred_at), COUNT(*),
		       (ARRAY_AGG(path ORDER BY occurred_at, event_id))[1],
		       (ARRAY_AGG(path ORDER BY occurred_at DESC, event_id DESC))[1],
		       COUNT(*) = 1
		FROM events_v2
		WHERE occurred_at >= $1 AND occurred_at < $2
		GROUP BY site_id, session, visitor
		ON CONFLICT (site_id, session_id) DO UPDATE SET
			ended_at = EXCLUDED.ended_at,
			events = EXCLUDED.events,
			exit_path = EXCLUDED.exit_path,
			is_bounce = EXCLUDED.is_bounce
	`, from, to)
	if err != nil {
		return 0, fmt.Errorf("v2 finalize sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

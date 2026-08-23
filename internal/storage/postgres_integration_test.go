package storage

// V2 writer integration tests (plan 3.9). Skipped unless INTEGRATION_DB_DSN
// is set; applies all migrations to a throwaway database.
//
//	INTEGRATION_DB_DSN=postgres://... go test ./internal/storage/... -count=1 -v

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/sketch"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testPool(t *testing.T) *pgxpool.Pool {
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
	dbName := "storage_it_" + hex(time.Now().UnixNano())
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+dbName); err != nil {
		t.Fatalf("create db: %v", err)
	}
	t.Cleanup(func() {
		drop, err := pgx.Connect(ctx, dsn)
		if err == nil {
			_, _ = drop.Exec(context.Background(), `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`)
			_ = drop.Close(context.Background())
		}
		_ = admin.Close(context.Background())
	})

	u := dsnRewrite(t, dsn, dbName)
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	files, _ := filepath.Glob(filepath.Join("..", "..", "infra", "migrations", "*.up.sql"))
	sort.Strings(files)
	for _, f := range files {
		sql, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("migrate %s: %v", f, err)
		}
	}
	return pool
}

func dsnRewrite(t *testing.T, dsn, db string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.Path = "/" + db
	return u.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func hex(v int64) string {
	const digits = "0123456789abcdef"
	if v == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = digits[v&0xF]
		v >>= 4
	}
	return string(b[i:])
}

func ev(id, visitor, session, path string, ts int64) Event {
	return Event{
		SiteID: "site_v2", EventID: id, Name: "pageview", Host: "bench.local",
		Path: path, Source: "direct", Medium: "none", Country: "Local",
		OS: "iOS", Browser: "Safari", Device: "mobile",
		Visitor: visitor, Session: session, OccurredAt: ts, ReceivedAt: ts + 1000,
	}
}

func count(t *testing.T, ctx context.Context, pool *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", q, err)
	}
	return n
}

func TestV2WriteAndReplayIsZeroDelta(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	writer := NewPostgresWriter(pool)

	base := int64(1_800_000_000_000_000) // aligned to some hour
	batch := []Event{
		ev("e1", "v1", "s1", "/a", base),
		ev("e2", "v1", "s1", "/b", base+1), // second view, same session
		ev("e3", "v2", "s2", "/a", base+2), // bounce session
		{SiteID: "site_v2", EventID: "e4", Name: "signup", Host: "bench.local", // non-pageview
			Path: "/a", Source: "direct", Medium: "none", Country: "Local", OS: "iOS",
			Browser: "Safari", Device: "mobile", Visitor: "v3", Session: "s3",
			OccurredAt: base + 3, ReceivedAt: base + 3},
	}

	if n, err := writer.WriteBatch(ctx, batch); err != nil || n != 4 {
		t.Fatalf("first write: admitted=%d err=%v", n, err)
	}

	// Facts and sessions.
	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM events_v2`); got != 4 {
		t.Fatalf("events_v2 = %d", got)
	}
	if got := count(t, ctx, pool, `SELECT events FROM sessions_v2 WHERE session_id='s1'`); got != 2 {
		t.Fatalf("s1 events = %d", got)
	}
	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM sessions_v2 WHERE session_id='s1' AND is_bounce`); got != 0 {
		t.Fatal("s1 (2 events) must not be a bounce")
	}
	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM sessions_v2 WHERE session_id='s2' AND is_bounce`); got != 1 {
		t.Fatal("s2 (1 event) must be a bounce")
	}

	// Site grain: 3 pageviews, 4 events, 3 session starts, 2 bounces
	// (s2 with one pageview AND s3 with only the signup event), ~3 unique
	// visitors.
	var views, events, sessions, bounces int64
	var hllRaw []byte
	if err := pool.QueryRow(ctx, `SELECT views, events, sessions, bounces, visitors_hll FROM agg2_site_hourly`).Scan(
		&views, &events, &sessions, &bounces, &hllRaw); err != nil {
		t.Fatalf("site hourly: %v", err)
	}
	if views != 3 || events != 4 || sessions != 3 || bounces != 2 {
		t.Fatalf("site grain views=%d events=%d sessions=%d bounces=%d", views, events, sessions, bounces)
	}
	var h sketch.HyperLogLog
	if err := h.UnmarshalBinary(hllRaw); err != nil {
		t.Fatalf("hll unmarshal: %v", err)
	}
	if e := h.Estimate(); e < 3 || e > 4 {
		t.Fatalf("expected ~3 unique visitors, got %d", e)
	}
	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM agg2_pages_hourly`); got != 2 {
		t.Fatalf("pages rows = %d", got)
	}
	if got := count(t, ctx, pool, `SELECT views FROM agg2_pages_hourly WHERE path='/a'`); got != 2 {
		t.Fatalf("page /a views = %d", got)
	}
	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM agg2_site_daily`); got != 1 {
		t.Fatalf("daily rows = %d", got)
	}

	// REPLAY: zero admitted, zero side effects anywhere — including the
	// HLL bytes, proving redelivery cannot inflate unique counts.
	before := count(t, ctx, pool, `SELECT COUNT(*) FROM events_v2`) +
		count(t, ctx, pool, `SELECT SUM(events) FROM sessions_v2`)
	if n, err := writer.WriteBatch(ctx, batch); err != nil || n != 0 {
		t.Fatalf("replay: admitted=%d err=%v (must be 0/nil)", n, err)
	}
	if got := count(t, ctx, pool, `SELECT views+events+sessions+bounces FROM agg2_site_hourly`); got != 3+4+3+2 {
		t.Fatalf("replay changed site grain totals: %d", got)
	}
	var hllAfter []byte
	_ = pool.QueryRow(ctx, `SELECT visitors_hll FROM agg2_site_hourly`).Scan(&hllAfter)
	if string(hllAfter) != string(hllRaw) {
		t.Fatal("CRITICAL: replay changed the HLL sketch bytes")
	}
	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM events_v2`); got != 4 {
		t.Fatalf("replay duplicated facts: %d", got)
	}
	_ = before

	// Incremental batch in the same hour merges the sketch.
	if n, err := writer.WriteBatch(ctx, []Event{ev("e5", "v4", "s4", "/c", base+4)}); err != nil || n != 1 {
		t.Fatalf("incremental write: %d %v", n, err)
	}
	var merged []byte
	_ = pool.QueryRow(ctx, `SELECT visitors_hll FROM agg2_site_hourly`).Scan(&merged)
	var hm sketch.HyperLogLog
	if err := hm.UnmarshalBinary(merged); err != nil {
		t.Fatalf("merged unmarshal: %v", err)
	}
	if e := hm.Estimate(); e < 4 || e > 5 {
		t.Fatalf("expected ~4 visitors after merge, got %d", e)
	}
	if got := count(t, ctx, pool, `SELECT views FROM agg2_pages_hourly WHERE path='/a'`); got != 2 {
		t.Fatalf("incremental batch must not change /a: %d", got)
	}
}

func TestV2ConcurrentWritersMergeCorrectly(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	writer := NewPostgresWriter(pool)

	const per = 50
	base := int64(1_800_000_000_000_000)

	errs := make(chan error, 4)
	for w := 0; w < 4; w++ {
		go func(w int) {
			batch := make([]Event, per)
			for i := 0; i < per; i++ {
				batch[i] = ev(
					"c-"+itoa(w)+"-"+itoa(i),
					"cv-"+itoa(w*per+i), // 200 distinct visitors
					"cs-"+itoa(w)+"-"+itoa(i%10),
					"/p"+itoa(i%5), base+int64(i))
			}
			_, err := writer.WriteBatch(ctx, batch)
			errs <- err
		}(w)
	}
	for w := 0; w < 4; w++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent writer %d: %v", w, err)
		}
	}

	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM events_v2`); got != 200 {
		t.Fatalf("events = %d, want 200", got)
	}
	var views, events int64
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT views, events, visitors_hll FROM agg2_site_hourly`).Scan(&views, &events, &raw); err != nil {
		t.Fatalf("site hourly: %v", err)
	}
	if views != 200 || events != 200 {
		t.Fatalf("views=%d events=%d, want 200/200 — lost updates under concurrency", views, events)
	}
	var h sketch.HyperLogLog
	if err := h.UnmarshalBinary(raw); err != nil {
		t.Fatalf("hll: %v", err)
	}
	est := h.Estimate()
	if est < 190 || est > 210 {
		t.Fatalf("HLL estimate %d far from 200 — lost sketch merges under concurrency", est)
	}
}

func TestV2DeferredSessionsMatchSync(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	syncW := NewPostgresWriter(pool) // sync + LRU
	deferredW := NewPostgresWriter(pool, WithSessionMode(SessionDeferred))

	base := int64(1_900_000_000_000_000)
	batch := func(site string) []Event {
		return []Event{
			ev("d1-"+site, site+"-v1", site+"-s1", "/a", base),
			ev("d2-"+site, site+"-v1", site+"-s1", "/b", base+1),
			ev("d3-"+site, site+"-v2", site+"-s2", "/a", base+2),
		}
	}

	// Sync path writes sessions in-transaction.
	if _, err := syncW.WriteBatch(ctx, batch("sync")); err != nil {
		t.Fatalf("sync write: %v", err)
	}
	// Deferred path: no sessions rows yet.
	if _, err := deferredW.WriteBatch(ctx, batch("defr")); err != nil {
		t.Fatalf("deferred write: %v", err)
	}
	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM sessions_v2 WHERE site_id='defr'`); got != 0 {
		t.Fatalf("deferred mode must not write sessions in-tx, got %d rows", got)
	}

	// The session worker finalizes from the facts.
	if _, err := deferredW.FinalizeSessions(ctx, base-1, base+100); err != nil {
		t.Fatalf("finalize: %v", err)
	}

	rows := func(site string) (string, string) {
		var out string
		q := `SELECT site_id||':'||session_id||':'||visitor||':'||events||':'||entry_path||':'||exit_path||':'||is_bounce
		      FROM sessions_v2 WHERE site_id=$1 ORDER BY session_id`
		r, err := pool.Query(ctx, q, site)
		if err != nil {
			t.Fatalf("query %s: %v", site, err)
		}
		defer r.Close()
		for r.Next() {
			var line string
			if err := r.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out += line + ";"
		}
		// Normalize the site tag out for comparison.
		return out, ""
	}
	syncRows, _ := rows("sync")
	defrRows, _ := rows("defr")
	norm := func(s, site string) string { return replaceAll(s, site+":", "") }
	if norm(syncRows, "sync") != norm(defrRows, "defr") {
		t.Fatalf("deferred sessions differ from sync:\n sync=%s\n defr=%s", syncRows, defrRows)
	}
}

func replaceAll(s, old, new string) string {
	for {
		t := replaceOne(s, old, new)
		if t == s {
			return s
		}
		s = t
	}
}

func replaceOne(s, old, new string) string {
	for i := 0; i+len(old) <= len(s); i++ {
		if s[i:i+len(old)] == old {
			return s[:i] + new + s[i+len(old):]
		}
	}
	return s
}

func TestV2MultiHourBatchSpanningDayBoundary(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	writer := NewPostgresWriter(pool)

	// Base timestamp aligned to a day boundary (midnight)
	base := int64(1_800_000_000_000_000)
	day1Hour1 := base + 10*3600*1_000_000 // 10:00:00 on day 1
	day1Hour2 := base + 11*3600*1_000_000 // 11:00:00 on day 1
	day2Hour1 := base + 25*3600*1_000_000 // 01:00:00 on day 2

	batch := []Event{
		ev("mh-1", "v1", "s1", "/a", day1Hour1),
		ev("mh-2", "v2", "s2", "/a", day1Hour2), // Same day, different hour
		ev("mh-3", "v3", "s3", "/a", day2Hour1), // Next day
	}

	n, err := writer.WriteBatch(ctx, batch)
	if err != nil {
		t.Fatalf("WriteBatch multi-hour failed: %v", err)
	}
	if n != 3 {
		t.Fatalf("admitted = %d, want 3", n)
	}

	// Verify daily aggregations: 2 daily rows (day1 with 2 events/views, day2 with 1)
	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM agg2_site_daily WHERE site_id='site_v2'`); got != 2 {
		t.Fatalf("agg2_site_daily rows = %d, want 2", got)
	}
	if got := count(t, ctx, pool, `SELECT views FROM agg2_site_daily WHERE site_id='site_v2' AND day=$1`, dayBucket(day1Hour1)); got != 2 {
		t.Fatalf("day 1 views = %d, want 2", got)
	}
	if got := count(t, ctx, pool, `SELECT views FROM agg2_site_daily WHERE site_id='site_v2' AND day=$1`, dayBucket(day2Hour1)); got != 1 {
		t.Fatalf("day 2 views = %d, want 1", got)
	}

	// Verify hourly aggregations: 3 hourly rows
	if got := count(t, ctx, pool, `SELECT COUNT(*) FROM agg2_site_hourly WHERE site_id='site_v2'`); got != 3 {
		t.Fatalf("agg2_site_hourly rows = %d, want 3", got)
	}
}


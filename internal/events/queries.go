package events

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// JSON shapes match what the dashboard already consumes.

type TimeRange struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Interval string    `json:"interval,omitempty"`
}

type Totals struct {
	Pageviews      int64   `json:"pageviews"`
	Visitors       int64   `json:"visitors"`
	Sessions       int64   `json:"sessions"`
	BounceRate     float64 `json:"bounce_rate"`
	AvgTimeSeconds float64 `json:"avg_time_seconds"`
}

type Bucket struct {
	BucketStart time.Time `json:"bucket_start"`
	Pageviews   int64     `json:"pageviews"`
	Visitors    int64     `json:"visitors"`
	Sessions    int64     `json:"sessions"`
}

type Overview struct {
	SiteID     string    `json:"site_id"`
	Range      TimeRange `json:"range"`
	Totals     Totals    `json:"totals"`
	Timeseries []Bucket  `json:"timeseries"`
}

type Page struct {
	PageURL        string  `json:"page_url"`
	PagePath       string  `json:"page_path"`
	Pageviews      int64   `json:"pageviews"`
	Visitors       int64   `json:"visitors"`
	AvgTimeSeconds float64 `json:"avg_time_seconds"`
	EntryCount     int64   `json:"entry_count"`
}

type Source struct {
	Source   string `json:"source"`
	Medium   string `json:"medium"`
	Campaign string `json:"campaign"`
	Referrer string `json:"referrer"`
	Visitors int64  `json:"visitors"`
	Sessions int64  `json:"sessions"`
}

type Country struct {
	Country   string `json:"country"`
	Pageviews int64  `json:"pageviews"`
	Visitors  int64  `json:"visitors"`
	Sessions  int64  `json:"sessions"`
}

type Device struct {
	Name     string `json:"name"`
	Visitors int64  `json:"visitors"`
	Sessions int64  `json:"sessions"`
}

type Count struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

type Realtime struct {
	SiteID         string    `json:"site_id"`
	WindowMinutes  int       `json:"window_minutes"`
	ActiveVisitors int64     `json:"active_visitors"`
	Pageviews      int64     `json:"recent_pageviews"`
	Events         int64     `json:"recent_events"`
	TopPages       []Count   `json:"top_pages"`
	TopReferrers   []Count   `json:"top_referrers"`
	GeneratedAt    time.Time `json:"generated_at"`
}

// scope is the WHERE clause shared by every range query: $1 site, $2 from, $3 to.
const scope = `site_id = $1 AND ts >= $2 AND ts < $3`

func (s *Store) Overview(ctx context.Context, siteID string, from, to time.Time, interval string) (*Overview, error) {
	if interval != "hour" && interval != "day" {
		return nil, fmt.Errorf("invalid interval %q", interval)
	}
	from, to = from.UTC(), to.UTC()
	out := &Overview{SiteID: siteID, Range: TimeRange{from, to, interval}, Timeseries: []Bucket{}}

	// Sessions are grouped over the whole range, so a session split across
	// many writes still counts once. Bounce = at most one pageview.
	var bounces int64
	err := s.db.QueryRowContext(ctx, `
		WITH s AS (
			SELECT count(*) FILTER (WHERE name = 'pageview') AS pv,
			       date_diff('millisecond', min(ts), max(ts)) / 1000.0 AS dur,
			       any_value(visitor) AS visitor
			FROM events WHERE `+scope+` GROUP BY session
		)
		SELECT coalesce(sum(pv), 0), count(DISTINCT visitor),
		       count(*), count(*) FILTER (WHERE pv <= 1), coalesce(avg(dur), 0)
		FROM s`, siteID, from, to,
	).Scan(&out.Totals.Pageviews, &out.Totals.Visitors, &out.Totals.Sessions, &bounces, &out.Totals.AvgTimeSeconds)
	if err != nil {
		return nil, err
	}
	if out.Totals.Sessions > 0 {
		out.Totals.BounceRate = float64(bounces) / float64(out.Totals.Sessions)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT date_trunc('`+interval+`', ts) AS b,
		       count(*) FILTER (WHERE name = 'pageview'), count(DISTINCT visitor), count(DISTINCT session)
		FROM events WHERE `+scope+` GROUP BY b ORDER BY b`, siteID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b Bucket
		if err := rows.Scan(&b.BucketStart, &b.Pageviews, &b.Visitors, &b.Sessions); err != nil {
			return nil, err
		}
		out.Timeseries = append(out.Timeseries, b)
	}
	return out, rows.Err()
}

// Pages ranks pages by pageviews. Time on page is the gap to the next
// pageview in the same session; entry_count counts sessions that started there.
func (s *Store) Pages(ctx context.Context, siteID string, from, to time.Time, limit int) ([]Page, error) {
	return list(ctx, s.db, `
		WITH pv AS (
			SELECT visitor, host, path, ts,
			       lead(ts) OVER w AS nxt, row_number() OVER w AS rn
			FROM events WHERE `+scope+` AND name = 'pageview'
			WINDOW w AS (PARTITION BY session ORDER BY ts)
		)
		SELECT 'https://' || any_value(host) || path, path, count(*), count(DISTINCT visitor),
		       coalesce(avg(date_diff('millisecond', ts, nxt)) / 1000.0, 0),
		       count(*) FILTER (WHERE rn = 1)
		FROM pv GROUP BY path ORDER BY 3 DESC, path LIMIT $4`, []any{siteID, from.UTC(), to.UTC(), limit},
		func(r *sql.Rows, p *Page) error {
			return r.Scan(&p.PageURL, &p.PagePath, &p.Pageviews, &p.Visitors, &p.AvgTimeSeconds, &p.EntryCount)
		})
}

// Sources attributes each session to the source of its first event, so
// internal navigation never shows up as a referral.
func (s *Store) Sources(ctx context.Context, siteID string, from, to time.Time, limit int) ([]Source, error) {
	return list(ctx, s.db, `
		WITH s AS (
			SELECT any_value(visitor) AS visitor,
			       arg_min(source, ts) AS source, arg_min(medium, ts) AS medium,
			       arg_min(campaign, ts) AS campaign, arg_min(ref_host, ts) AS ref
			FROM events WHERE `+scope+` GROUP BY session
		)
		SELECT coalesce(source, ''), coalesce(medium, ''), coalesce(campaign, ''), coalesce(ref, ''),
		       count(DISTINCT visitor), count(*)
		FROM s GROUP BY ALL ORDER BY 6 DESC, 1 LIMIT $4`, []any{siteID, from.UTC(), to.UTC(), limit},
		func(r *sql.Rows, x *Source) error {
			return r.Scan(&x.Source, &x.Medium, &x.Campaign, &x.Referrer, &x.Visitors, &x.Sessions)
		})
}

func (s *Store) Countries(ctx context.Context, siteID string, from, to time.Time, limit int) ([]Country, error) {
	return list(ctx, s.db, `
		SELECT coalesce(country, 'Unknown') AS c, count(*) FILTER (WHERE name = 'pageview'),
		       count(DISTINCT visitor), count(DISTINCT session)
		FROM events WHERE `+scope+` GROUP BY c ORDER BY 3 DESC, c LIMIT $4`, []any{siteID, from.UTC(), to.UTC(), limit},
		func(r *sql.Rows, c *Country) error { return r.Scan(&c.Country, &c.Pageviews, &c.Visitors, &c.Sessions) })
}

// Devices breaks traffic down by one of: device, browser, os.
func (s *Store) Devices(ctx context.Context, siteID string, from, to time.Time, by string, limit int) ([]Device, error) {
	switch by {
	case "device", "browser", "os":
	default:
		return nil, fmt.Errorf("invalid breakdown %q", by)
	}
	return list(ctx, s.db, `
		SELECT coalesce(`+by+`, 'Unknown') AS d, count(DISTINCT visitor), count(DISTINCT session)
		FROM events WHERE `+scope+` GROUP BY d ORDER BY 2 DESC, d LIMIT $4`, []any{siteID, from.UTC(), to.UTC(), limit},
		func(r *sql.Rows, d *Device) error { return r.Scan(&d.Name, &d.Visitors, &d.Sessions) })
}

// Realtime summarizes the last few minutes.
func (s *Store) Realtime(ctx context.Context, siteID string, now time.Time) (*Realtime, error) {
	const window = 5
	to := now.UTC()
	from := to.Add(-window * time.Minute)
	out := &Realtime{SiteID: siteID, WindowMinutes: window, GeneratedAt: to}
	if err := s.db.QueryRowContext(ctx, `
		SELECT count(DISTINCT visitor), count(*) FILTER (WHERE name = 'pageview'), count(*)
		FROM events WHERE `+scope, siteID, from, to.Add(time.Second),
	).Scan(&out.ActiveVisitors, &out.Pageviews, &out.Events); err != nil {
		return nil, err
	}
	var err error
	scan := func(r *sql.Rows, c *Count) error { return r.Scan(&c.Name, &c.Count) }
	if out.TopPages, err = list(ctx, s.db, `
		SELECT path, count(*) FROM events WHERE `+scope+` AND name = 'pageview'
		GROUP BY path ORDER BY 2 DESC, path LIMIT 10`, []any{siteID, from, to.Add(time.Second)}, scan); err != nil {
		return nil, err
	}
	if out.TopReferrers, err = list(ctx, s.db, `
		SELECT ref_host, count(*) FROM events WHERE `+scope+` AND coalesce(ref_host, '') <> ''
		GROUP BY ref_host ORDER BY 2 DESC, ref_host LIMIT 10`, []any{siteID, from, to.Add(time.Second)}, scan); err != nil {
		return nil, err
	}
	return out, nil
}

// list runs q and scans every row into a fresh slice (never nil, so JSON is []).
func list[T any](ctx context.Context, db *sql.DB, q string, args []any, scan func(*sql.Rows, *T) error) ([]T, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var v T
		if err := scan(rows, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

package query

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func GetRealtime(ctx context.Context, db *pgxpool.Pool, siteID string) (*RealtimeResult, error) {
	return getRealtime(ctx, db, siteID, time.Now().UTC())
}

type realtimeQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func getRealtime(ctx context.Context, db realtimeQuerier, siteID string, now time.Time) (*RealtimeResult, error) {
	res := &RealtimeResult{
		SiteID:        siteID,
		WindowMinutes: 30,
		TopPages:      []RealtimePage{},
		TopReferrers:  []RealtimeReferrer{},
		GeneratedAt:   now.UTC(),
	}

	cutoff := now.UTC().Add(-30 * time.Minute).UnixMicro()

	// Quick stats from events_v2
	statsQuery := `
		SELECT 
			COUNT(DISTINCT visitor),
			COUNT(*) FILTER (WHERE name = 'pageview'),
			COUNT(*)
		FROM events_v2
		WHERE site_id = $1 AND occurred_at >= $2
	`
	if err := db.QueryRow(ctx, statsQuery, siteID, cutoff).Scan(
		&res.ActiveVisitors,
		&res.RecentPageviews,
		&res.RecentEvents,
	); err != nil {
		return nil, err
	}

	// Top pages
	pagesQuery := `
		SELECT path, COUNT(*)
		FROM events_v2
		WHERE site_id = $1 AND occurred_at >= $2 AND name = 'pageview'
		GROUP BY 1
		ORDER BY 2 DESC
		LIMIT 10
	`
	pRows, err := db.Query(ctx, pagesQuery, siteID, cutoff)
	if err != nil {
		return nil, err
	}
	defer pRows.Close()
	for pRows.Next() {
		var p RealtimePage
		if err := pRows.Scan(&p.PagePath, &p.Pageviews); err == nil {
			res.TopPages = append(res.TopPages, p)
		}
	}

	// Top referrers
	refQuery := `
		SELECT ref_host, COUNT(*)
		FROM events_v2
		WHERE site_id = $1 AND occurred_at >= $2 AND ref_host IS NOT NULL AND ref_host != ''
		GROUP BY 1
		ORDER BY 2 DESC
		LIMIT 10
	`
	rRows, err := db.Query(ctx, refQuery, siteID, cutoff)
	if err != nil {
		return nil, err
	}
	defer rRows.Close()
	for rRows.Next() {
		var r RealtimeReferrer
		if err := rRows.Scan(&r.Referrer, &r.Events); err == nil {
			res.TopReferrers = append(res.TopReferrers, r)
		}
	}

	return res, nil
}

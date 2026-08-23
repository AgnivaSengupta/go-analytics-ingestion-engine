package query

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func GetCountries(ctx context.Context, db *pgxpool.Pool, siteID string, from, to time.Time, limit int) (*CountriesResult, error) {
	if limit <= 0 || limit > 100 {
		limit = 100
	}

	liveStart := liveWindowStart("day", time.Now().UTC())
	aggregateTo := aggregateWindowEnd(to, liveStart)

	res := &CountriesResult{
		SiteID: siteID,
		Range: TimeRange{
			From: from,
			To:   to,
		},
		Countries: []TopCountry{},
	}

	query := `
		WITH combined AS (
			SELECT geo_country, pageviews, visitors, sessions
			FROM agg_geo_daily
			WHERE site_id = $1 AND day >= $2::date AND day < $3::date
			UNION ALL
			SELECT
				COALESCE(NULLIF(context->>'geo_country', ''), 'Unknown') AS geo_country,
				COUNT(*) FILTER (WHERE event_type = 'page' OR event_name = 'page_view') AS pageviews,
				COUNT(DISTINCT visitor_id) AS visitors,
				COUNT(DISTINCT session_id) AS sessions
			FROM events
			WHERE site_id = $1 AND occurred_at >= $4 AND occurred_at < $5
			GROUP BY 1
		)
		SELECT geo_country, SUM(pageviews) AS pv, SUM(visitors) AS v, SUM(sessions) AS s
		FROM combined
		GROUP BY 1
		ORDER BY v DESC, pv DESC
		LIMIT $6
	`

	rows, err := db.Query(ctx, query, siteID, from, aggregateTo, liveStart, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var c TopCountry
		if err := rows.Scan(&c.Country, &c.Pageviews, &c.Visitors, &c.Sessions); err != nil {
			return nil, err
		}
		res.Countries = append(res.Countries, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return res, nil
}

package query

import (
	"context"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/sketch"
	"github.com/jackc/pgx/v5/pgxpool"
)

func GetOverview(ctx context.Context, db *pgxpool.Pool, siteID string, from, to time.Time, interval string) (*OverviewResult, error) {
	fromMicro := from.UTC().UnixMicro()
	toMicro := to.UTC().UnixMicro()

	result := &OverviewResult{
		SiteID: siteID,
		Range: TimeRange{
			From:     from,
			To:       to,
			Interval: interval,
		},
		Timeseries: []OverviewTimeseries{},
	}

	table := "agg2_site_daily"
	grainCol := "day"
	if interval == "hour" {
		table = "agg2_site_hourly"
		grainCol = "hour"
	}

	query := `
		SELECT ` + grainCol + `, views, sessions, bounces, duration_us, visitors_hll
		FROM ` + table + `
		WHERE site_id = $1 AND ` + grainCol + ` >= $2 AND ` + grainCol + ` < $3
		ORDER BY ` + grainCol + ` ASC
	`

	rows, err := db.Query(ctx, query, siteID, fromMicro, toMicro)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	totalHLL := sketch.New()
	var totalViews, totalSessions, totalBounces, totalDuration int64

	for rows.Next() {
		var bucketMicro int64
		var views, sessions, bounces, duration int64
		var hllBytes []byte

		if err := rows.Scan(&bucketMicro, &views, &sessions, &bounces, &duration, &hllBytes); err != nil {
			return nil, err
		}

		var rowHLL sketch.HyperLogLog
		var rowVisitors int64
		if err := rowHLL.UnmarshalBinary(hllBytes); err == nil {
			rowVisitors = int64(rowHLL.Estimate())
			totalHLL.Merge(&rowHLL)
		}

		result.Timeseries = append(result.Timeseries, OverviewTimeseries{
			BucketStart: time.UnixMicro(bucketMicro).UTC(),
			Pageviews:   views,
			Visitors:    rowVisitors,
			Sessions:    sessions,
		})

		totalViews += views
		totalSessions += sessions
		totalBounces += bounces
		totalDuration += duration
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	result.Totals.Pageviews = totalViews
	result.Totals.Visitors = int64(totalHLL.Estimate())
	result.Totals.Sessions = totalSessions
	if totalSessions > 0 {
		result.Totals.BounceRate = float64(totalBounces) / float64(totalSessions)
		result.Totals.AvgTimeSeconds = float64(totalDuration) / float64(totalSessions) / 1_000_000.0
	}

	return result, nil
}

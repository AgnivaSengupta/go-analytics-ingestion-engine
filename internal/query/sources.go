package query

import (
	"context"
	"sort"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/sketch"
	"github.com/jackc/pgx/v5/pgxpool"
)

func GetSources(ctx context.Context, db *pgxpool.Pool, siteID string, from, to time.Time, limit int) (*SourcesResult, error) {
	if limit <= 0 || limit > 100 {
		limit = 100
	}

	fromMicro := from.UTC().UnixMicro()
	toMicro := to.UTC().UnixMicro()

	res := &SourcesResult{
		SiteID: siteID,
		Range: TimeRange{
			From: from,
			To:   to,
		},
		Sources: []TopSource{},
	}

	query := `
		SELECT source, medium, campaign, views, events, visitors_hll
		FROM agg2_sources_daily
		WHERE site_id = $1 AND day >= $2 AND day < $3
	`

	rows, err := db.Query(ctx, query, siteID, fromMicro, toMicro)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type sourceAccum struct {
		source, medium, campaign string
		events                   int64
		hll                      *sketch.HyperLogLog
	}
	sourceMap := make(map[string]*sourceAccum)

	for rows.Next() {
		var src, med string
		var camp *string
		var views, events int64
		var hllBytes []byte

		if err := rows.Scan(&src, &med, &camp, &views, &events, &hllBytes); err != nil {
			return nil, err
		}

		c := ""
		if camp != nil {
			c = *camp
		}

		key := src + "|" + med + "|" + c
		acc, ok := sourceMap[key]
		if !ok {
			acc = &sourceAccum{source: src, medium: med, campaign: c, hll: sketch.New()}
			sourceMap[key] = acc
		}
		acc.events += events

		var rowHLL sketch.HyperLogLog
		if err := rowHLL.UnmarshalBinary(hllBytes); err == nil {
			acc.hll.Merge(&rowHLL)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	list := make([]*sourceAccum, 0, len(sourceMap))
	for _, acc := range sourceMap {
		list = append(list, acc)
	}

	sort.Slice(list, func(i, j int) bool {
		visI := list[i].hll.Estimate()
		visJ := list[j].hll.Estimate()
		if visI == visJ {
			return list[i].events > list[j].events
		}
		return visI > visJ
	})

	if len(list) > limit {
		list = list[:limit]
	}

	for _, acc := range list {
		res.Sources = append(res.Sources, TopSource{
			Source:   acc.source,
			Medium:   acc.medium,
			Campaign: acc.campaign,
			Referrer: acc.source,
			Visitors: int64(acc.hll.Estimate()),
			Sessions: acc.events,
		})
	}

	return res, nil
}

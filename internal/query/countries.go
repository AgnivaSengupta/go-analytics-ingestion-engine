package query

import (
	"context"
	"sort"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/sketch"
	"github.com/jackc/pgx/v5/pgxpool"
)

func GetCountries(ctx context.Context, db *pgxpool.Pool, siteID string, from, to time.Time, limit int) (*CountriesResult, error) {
	if limit <= 0 || limit > 100 {
		limit = 100
	}

	fromMicro := from.UTC().UnixMicro()
	toMicro := to.UTC().UnixMicro()

	res := &CountriesResult{
		SiteID: siteID,
		Range: TimeRange{
			From: from,
			To:   to,
		},
		Countries: []TopCountry{},
	}

	query := `
		SELECT country, views, events, visitors_hll
		FROM agg2_geo_daily
		WHERE site_id = $1 AND day >= $2 AND day < $3
	`

	rows, err := db.Query(ctx, query, siteID, fromMicro, toMicro)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type countryAccum struct {
		country   string
		pageviews int64
		events    int64
		hll       *sketch.HyperLogLog
	}
	countryMap := make(map[string]*countryAccum)

	for rows.Next() {
		var country string
		var views, events int64
		var hllBytes []byte

		if err := rows.Scan(&country, &views, &events, &hllBytes); err != nil {
			return nil, err
		}

		acc, ok := countryMap[country]
		if !ok {
			acc = &countryAccum{country: country, hll: sketch.New()}
			countryMap[country] = acc
		}
		acc.pageviews += views
		acc.events += events

		var rowHLL sketch.HyperLogLog
		if err := rowHLL.UnmarshalBinary(hllBytes); err == nil {
			acc.hll.Merge(&rowHLL)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	list := make([]*countryAccum, 0, len(countryMap))
	for _, acc := range countryMap {
		list = append(list, acc)
	}

	sort.Slice(list, func(i, j int) bool {
		visI := list[i].hll.Estimate()
		visJ := list[j].hll.Estimate()
		if visI == visJ {
			return list[i].pageviews > list[j].pageviews
		}
		return visI > visJ
	})

	if len(list) > limit {
		list = list[:limit]
	}

	for _, acc := range list {
		res.Countries = append(res.Countries, TopCountry{
			Country:   acc.country,
			Pageviews: acc.pageviews,
			Visitors:  int64(acc.hll.Estimate()),
			Sessions:  acc.events,
		})
	}

	return res, nil
}

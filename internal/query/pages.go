package query

import (
	"context"
	"sort"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/sketch"
	"github.com/jackc/pgx/v5/pgxpool"
)

func GetPages(ctx context.Context, db *pgxpool.Pool, siteID string, from, to time.Time, limit int) (*PagesResult, error) {
	if limit <= 0 || limit > 100 {
		limit = 100
	}

	fromMicro := from.UTC().UnixMicro()
	toMicro := to.UTC().UnixMicro()

	res := &PagesResult{
		SiteID: siteID,
		Range: TimeRange{
			From: from,
			To:   to,
		},
		Pages: []TopPage{},
	}

	query := `
		SELECT path, views, visitors_hll
		FROM agg2_pages_daily
		WHERE site_id = $1 AND day >= $2 AND day < $3
	`

	rows, err := db.Query(ctx, query, siteID, fromMicro, toMicro)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type pageAccum struct {
		path      string
		pageviews int64
		hll       *sketch.HyperLogLog
	}
	pageMap := make(map[string]*pageAccum)

	for rows.Next() {
		var path string
		var views int64
		var hllBytes []byte

		if err := rows.Scan(&path, &views, &hllBytes); err != nil {
			return nil, err
		}

		acc, ok := pageMap[path]
		if !ok {
			acc = &pageAccum{path: path, hll: sketch.New()}
			pageMap[path] = acc
		}
		acc.pageviews += views

		var rowHLL sketch.HyperLogLog
		if err := rowHLL.UnmarshalBinary(hllBytes); err == nil {
			acc.hll.Merge(&rowHLL)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	list := make([]*pageAccum, 0, len(pageMap))
	for _, acc := range pageMap {
		list = append(list, acc)
	}

	sort.Slice(list, func(i, j int) bool {
		if list[i].pageviews == list[j].pageviews {
			return list[i].path < list[j].path
		}
		return list[i].pageviews > list[j].pageviews
	})

	if len(list) > limit {
		list = list[:limit]
	}

	for _, acc := range list {
		res.Pages = append(res.Pages, TopPage{
			PagePath:  acc.path,
			PageURL:   acc.path,
			Pageviews: acc.pageviews,
			Visitors:  int64(acc.hll.Estimate()),
		})
	}

	return res, nil
}

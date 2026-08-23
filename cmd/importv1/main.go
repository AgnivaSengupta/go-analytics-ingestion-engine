// Command importv1 streams historical V1 events from the legacy JSONB events
// table, maps them to typed V2 events, and writes them via the V2 storage
// engine (PostgresWriter) in ordered batches.
//
// Because the V2 writer enforces (site_id, event_id) idempotency and merges
// HLL sketches cumulatively, the import is safe to re-run or resume.
//
// Usage:
//
//	go run ./cmd/importv1 [-dsn "$DB_DSN"] [-batch-size 1000] [-site site_123] [-from-id 0] [-dry-run]
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
	"github.com/AgnivaSengupta/analytics-engine/internal/enrich"
	"github.com/AgnivaSengupta/analytics-engine/internal/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	dsn := flag.String("dsn", os.Getenv("DB_DSN"), "PostgreSQL DSN (defaults to $DB_DSN)")
	batchSize := flag.Int("batch-size", 1000, "number of events per batch")
	siteID := flag.String("site", "", "filter to a specific site ID (empty = all sites)")
	fromID := flag.Int64("from-id", 0, "resume import from this V1 events table ID")
	dryRun := flag.Bool("dry-run", false, "scan and count events without writing to V2")
	flag.Parse()

	if *dsn == "" {
		*dsn = "postgres://postgres:password@localhost:5432/analytics?sslmode=disable"
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, *dsn)
	if err != nil {
		log.Fatalf("connect postgres: %v", err)
	}
	defer pool.Close()

	if *dryRun {
		var total int64
		query := `SELECT COUNT(*) FROM events WHERE id >= $1`
		args := []any{*fromID}
		if *siteID != "" {
			query += ` AND site_id = $2`
			args = append(args, *siteID)
		}
		if err := pool.QueryRow(ctx, query, args...).Scan(&total); err != nil {
			log.Fatalf("dry run count: %v", err)
		}
		fmt.Printf("dry-run: %d historical V1 events found for import starting from ID %d\n", total, *fromID)
		return
	}

	writer := storage.NewPostgresWriter(pool)

	log.Printf("Starting V1 to V2 data import (batch-size=%d, from-id=%d, site=%q)...", *batchSize, *fromID, *siteID)

	var lastID = *fromID
	var totalRead int64
	var totalAdmitted int64
	startTime := time.Now()

	for {
		if ctx.Err() != nil {
			log.Printf("Import interrupted at event ID %d (total processed: %d)", lastID, totalRead)
			return
		}

		query := `
			SELECT id, event_id, site_id, visitor_id, session_id, event_name, event_type,
			       occurred_at, received_at, page_url, page_path, referrer, user_agent,
			       properties, context
			FROM events
			WHERE id >= $1
		`
		args := []any{lastID}
		if *siteID != "" {
			query += ` AND site_id = $2 ORDER BY id ASC LIMIT $3`
			args = append(args, *siteID, *batchSize)
		} else {
			query += ` ORDER BY id ASC LIMIT $2`
			args = append(args, *batchSize)
		}

		rows, err := pool.Query(ctx, query, args...)
		if err != nil {
			log.Fatalf("query events: %v", err)
		}

		var v2Events []storage.Event
		var maxID int64
		rowCount := 0

		for rows.Next() {
			rowCount++
			var id int64
			var eventID, site, visitor, session, eventName, eventType string
			var occurredAt, receivedAt time.Time
			var pageURL, pagePath string
			var referrer, userAgent *string
			var propsJSON, ctxJSON []byte

			if err := rows.Scan(&id, &eventID, &site, &visitor, &session, &eventName, &eventType,
				&occurredAt, &receivedAt, &pageURL, &pagePath, &referrer, &userAgent,
				&propsJSON, &ctxJSON); err != nil {
				rows.Close()
				log.Fatalf("scan event: %v", err)
			}

			maxID = id
			lastID = id + 1

			var props map[string]any
			var ctxMap map[string]any
			if len(propsJSON) > 0 {
				_ = json.Unmarshal(propsJSON, &props)
			}
			if len(ctxJSON) > 0 {
				_ = json.Unmarshal(ctxJSON, &ctxMap)
			}

			var ref, ua string
			if referrer != nil {
				ref = *referrer
			}
			if userAgent != nil {
				ua = *userAgent
			}

			e := analytics.Event{
				EventID:    eventID,
				SiteID:     site,
				VisitorID:  visitor,
				SessionID:  session,
				EventName:  eventName,
				EventType:  eventType,
				OccurredAt: occurredAt.Format(time.RFC3339Nano),
				ReceivedAt: receivedAt.Format(time.RFC3339Nano),
				PageURL:    pageURL,
				PagePath:   pagePath,
				Referrer:   ref,
				UserAgent:  ua,
				Properties: props,
				Context:    ctxMap,
			}

			v2Events = append(v2Events, mapToV2(e, occurredAt, receivedAt))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			log.Fatalf("rows iteration: %v", err)
		}

		if rowCount == 0 {
			break
		}

		admitted, err := writer.WriteBatch(ctx, v2Events)
		if err != nil {
			log.Fatalf("write batch at id %d: %v", maxID, err)
		}

		totalRead += int64(len(v2Events))
		totalAdmitted += int64(admitted)

		log.Printf("Imported %d events (last id=%d, newly admitted=%d, total=%d)",
			len(v2Events), maxID, admitted, totalRead)
	}

	elapsed := time.Since(startTime)
	rate := float64(totalRead) / elapsed.Seconds()
	fmt.Printf("\n Import complete: %d events processed (%d newly admitted) in %s (%.0f events/s)\n",
		totalRead, totalAdmitted, elapsed.Round(time.Millisecond), rate)
}

func mapToV2(e analytics.Event, occurred, received time.Time) storage.Event {
	src, med := enrich.Source(e.Referrer)
	if s := ctxString(e.Context, "source"); s != "" {
		src = s
	}
	if m := ctxString(e.Context, "medium"); m != "" {
		med = m
	}

	return storage.Event{
		SiteID:     e.SiteID,
		EventID:    e.EventID,
		Name:       normalizeEventName(e.EventName),
		Host:       enrich.Host(e.PageURL),
		Path:       e.PagePath,
		Title:      titleOf(e.Properties),
		RefHost:    enrich.Host(e.Referrer),
		Source:     src,
		Medium:     med,
		Campaign:   ctxString(e.Context, "campaign"),
		Country:    geoCountryOf(e.Context),
		OS:         osOf(e.Context),
		Browser:    ctxString(e.Context, "browser"),
		Device:     deviceOf(e.Context),
		Visitor:    e.VisitorID,
		Session:    e.SessionID,
		OccurredAt: occurred.UnixMicro(),
		ReceivedAt: received.UnixMicro(),
	}
}

func normalizeEventName(name string) string {
	if name == "page_view" || name == "pageview" {
		return "pageview"
	}
	return name
}

func titleOf(props map[string]any) string {
	if props == nil {
		return ""
	}
	if v, ok := props["title"].(string); ok {
		return v
	}
	return ""
}

func geoCountryOf(m map[string]any) string {
	if m == nil {
		return ""
	}
	if v, ok := m["geo_country"].(string); ok && v != "" {
		return v
	}
	if v, ok := m["country"].(string); ok && v != "" {
		return v
	}
	if geo, ok := m["geo"].(map[string]any); ok {
		if c, ok := geo["country"].(string); ok {
			return c
		}
	}
	return ""
}

func osOf(m map[string]any) string {
	if m == nil {
		return ""
	}
	if v, ok := m["os_name"].(string); ok && v != "" {
		return v
	}
	if v, ok := m["os"].(string); ok && v != "" {
		return v
	}
	return ""
}

func deviceOf(m map[string]any) string {
	if m == nil {
		return ""
	}
	if v, ok := m["device_type"].(string); ok && v != "" {
		return v
	}
	if v, ok := m["device"].(string); ok && v != "" {
		return v
	}
	return ""
}

func ctxString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// Suppress unused imports warning if any
var _ = pgx.ErrNoRows

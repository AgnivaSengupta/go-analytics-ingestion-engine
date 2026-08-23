package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/metrics"
	"github.com/AgnivaSengupta/analytics-engine/internal/storage"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron/v3"
)

func main() {
	dbURL := os.Getenv("DB_DSN")
	if dbURL == "" {
		dbURL = "postgres://postgres:password@localhost:5432/analytics?sslmode=disable"
	}

	dbPool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		log.Fatal(err)
	}
	defer dbPool.Close()

	writer := storage.NewPostgresWriter(dbPool)
	c := cron.New()

	// 1. Session Finalizer (every 5 minutes): Materializes session facts for idle sessions
	_, err = c.AddFunc("*/5 * * * *", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		now := time.Now().UTC()
		// Finalize trailing 2-hour window
		from := now.Add(-2 * time.Hour).UnixMicro()
		to := now.Add(-30 * time.Minute).UnixMicro()

		n, err := writer.FinalizeSessions(ctx, from, to)
		if err != nil {
			log.Printf("Session finalizer failed: %v", err)
		} else if n > 0 {
			log.Printf("Session finalizer updated %d sessions in window [%s, %s]",
				n, now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-30*time.Minute).Format(time.RFC3339))
		}
	})
	if err != nil {
		log.Fatalf("register session finalizer cron: %v", err)
	}

	// 2. Compactor / Hourly TTL Pruner (every hour):
	// In the V2 write path, events synchronously update BOTH agg2_*_hourly and
	// agg2_*_daily in the ingestion transaction. Because the daily tier is
	// maintained in real-time with mergeable HLL sketches, the compactor does
	// not need to roll up hourly rows into daily rows; its sole role is to
	// prune hourly records older than 48 hours to bound table growth.
	_, err = c.AddFunc("0 * * * *", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		cutoff := time.Now().UTC().Add(-48 * time.Hour).UnixMicro()
		tables := []string{
			"agg2_site_hourly",
			"agg2_pages_hourly",
			"agg2_sources_hourly",
			"agg2_geo_hourly",
			"agg2_devices_hourly",
		}

		for _, table := range tables {
			tag, err := dbPool.Exec(ctx, "DELETE FROM "+table+" WHERE hour < $1", cutoff)
			if err != nil {
				log.Printf("Compactor failed for %s: %v", table, err)
			} else if tag.RowsAffected() > 0 {
				log.Printf("Compactor pruned %d rows from %s older than 48h", tag.RowsAffected(), table)
			}
		}
	})
	if err != nil {
		log.Fatalf("register compactor cron: %v", err)
	}

	// 3. Reconciler (every 15 minutes): Full reconciliation on trailing 48h
	_, err = c.AddFunc("*/15 * * * *", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		now := time.Now().UTC()
		from := now.Add(-48 * time.Hour).UnixMicro()
		to := now.UnixMicro()

		n, err := writer.FinalizeSessions(ctx, from, to)
		if err != nil {
			log.Printf("Reconciler failed: %v", err)
			metrics.RecordRollupRun(false)
		} else {
			metrics.RecordRollupRun(true)
			if n > 0 {
				log.Printf("Reconciler verified %d sessions in 48h trailing window", n)
			}
		}
	})
	if err != nil {
		log.Fatalf("register reconciler cron: %v", err)
	}

	// 4. Retention Pruner (daily at 03:00 UTC): Prunes resolved DLQ entries older than 30d
	_, err = c.AddFunc("0 3 * * *", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		dlqCutoff := time.Now().UTC().Add(-30 * 24 * time.Hour)
		tag, err := dbPool.Exec(ctx, "DELETE FROM dead_letter_events WHERE status = 'replayed' AND replayed_at < $1", dlqCutoff)
		if err != nil {
			log.Printf("Retention pruner failed for dead_letter_events: %v", err)
		} else if tag.RowsAffected() > 0 {
			log.Printf("Retention pruner deleted %d resolved dead-letter records >30d", tag.RowsAffected())
		}
	})
	if err != nil {
		log.Fatalf("register retention pruner cron: %v", err)
	}

	c.Start()
	log.Println("V2 Cron Service started (Session Finalizer, Compactor, Reconciler, Retention Pruner)")

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig

	log.Println("Shutting down cron service...")
	c.Stop()
}

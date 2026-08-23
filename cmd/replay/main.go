// Command replay re-enqueues dead-lettered events through the normal queue
// so they get another chance at processing.
//
//	dead_letter_events → re-enqueue → normal processing → mark replayed
//
// The worker confirms success: its committing transaction flips
// status='replayed' for every dead-lettered event it durably handles
// (cmd/worker markReplayedSQL). Replay itself is idempotent — the
// (site_id, event_id) gate absorbs duplicate re-enqueues — so re-running is
// always safe.
//
// Usage:
//
//	go run ./cmd/replay -dsn "$DB_DSN" [-redis "$REDIS_DSN"]
//	                    [-limit 1000] [-dry-run] [-transport stream|list]
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/AgnivaSengupta/analytics-engine/internal/dlq"
	"github.com/AgnivaSengupta/analytics-engine/internal/queue"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	dsn := flag.String("dsn", os.Getenv("DB_DSN"), "Postgres DSN (defaults to $DB_DSN)")
	redisDSN := flag.String("redis", os.Getenv("REDIS_DSN"), "Redis DSN (defaults to $REDIS_DSN)")
	limit := flag.Int("limit", dlq.DefaultLimit, "maximum pending rows to replay in one run")
	dryRun := flag.Bool("dry-run", false, "list what would be replayed without enqueuing")
	transport := flag.String("transport", "stream", "queue transport to re-enqueue through: stream | list")
	flag.Parse()

	if *dsn == "" {
		log.Fatal("-dsn or $DB_DSN is required")
	}
	if !*dryRun && *redisDSN == "" && os.Getenv("REDIS_DSN") == "" {
		// queue.InitRedis falls back to localhost:6379; only warn.
		log.Printf("no -redis/$REDIS_DSN given, defaulting to redis://localhost:6379")
	}

	pool, err := pgxpool.New(context.Background(), *dsn)
	if err != nil {
		log.Fatalf("connect database: %v", err)
	}
	defer pool.Close()

	ctx := context.Background()

	if *dryRun {
		stats, err := dlq.Replay(ctx, pool, nil, *limit, true)
		if err != nil {
			log.Fatalf("dry run: %v", err)
		}
		fmt.Printf("dry run: %d pending dead-lettered events would be replayed\n", stats.Selected)
		return
	}

	if err := queue.InitRedis(*redisDSN); err != nil {
		log.Fatalf("connect redis: %v", err)
	}
	defer queue.Client.Close()

	var producer queue.Producer
	switch *transport {
	case "list":
		producer = queue.NewListQueue(queue.Client, queue.DefaultQueueName)
	default:
		producer = queue.NewStreamQueue(queue.Client, queue.DefaultStreamName)
	}

	stats, err := dlq.Replay(ctx, pool, producer, *limit, false)
	if err != nil {
		log.Fatalf("replay: %v", err)
	}
	fmt.Printf("replay complete: %d selected, %d re-enqueued (worker marks them 'replayed' once processed)\n",
		stats.Selected, stats.Requeued)
}

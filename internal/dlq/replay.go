// Package dlq re-enqueues dead-lettered events through the normal queue so
// they get another chance at processing, with replay bookkeeping.
//
// The full loop:
//
//	dead_letter_events (status='pending')
//	       ↓  Replay() re-enqueues payloads, marks replay_status='requeued'
//	normal processing (worker)
//	       ↓  commit succeeds
//	worker marks status='replayed', replayed_at=NOW() (see markReplayedSQL
//	in cmd/worker — atomic with the committing transaction)
//
// Replay is idempotent end to end:
//   - re-enqueued events re-enter through the (site_id, event_id)
//     idempotency gate, so duplicate re-enqueues write zero rows;
//   - rows already 'replayed' are not selected again;
//   - re-running while a previous replay is still queued re-enqueues
//     duplicates that the gate absorbs; replay_attempts records each run.
package dlq

import (
	"context"
	"fmt"

	"github.com/AgnivaSengupta/analytics-engine/internal/queue"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultLimit caps how many pending rows one Replay run re-enqueues.
const DefaultLimit = 1000

// Stats reports what one replay run did.
type Stats struct {
	Selected int // pending rows found
	Requeued int // rows successfully re-enqueued and marked 'requeued'
}

// Replay re-enqueues up to limit pending dead-lettered events through the
// producer and marks them requeued. With dryRun set, it only reports what
// would be replayed. A push failure aborts before any row is marked, so a
// partially replayed backlog can simply be replayed again.
func Replay(ctx context.Context, db *pgxpool.Pool, producer queue.Producer, limit int, dryRun bool) (Stats, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}

	rows, err := db.Query(ctx, `
		SELECT id, payload FROM dead_letter_events
		WHERE status = 'pending'
		ORDER BY first_failed_at ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return Stats{}, fmt.Errorf("select dead letters: %w", err)
	}
	defer rows.Close()

	var ids []int64
	var payloads [][]byte
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			return Stats{}, fmt.Errorf("scan dead letter: %w", err)
		}
		ids = append(ids, id)
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		return Stats{}, fmt.Errorf("iterate dead letters: %w", err)
	}

	stats := Stats{Selected: len(ids)}
	if dryRun || len(ids) == 0 {
		return stats, nil
	}

	// Push in transport-sized batches. Producer.Push retries internally; a
	// hard failure here means rows stay untouched for the next run.
	for start := 0; start < len(payloads); start += queue.BatchSize {
		end := start + queue.BatchSize
		if end > len(payloads) {
			end = len(payloads)
		}
		if err := producer.Push(ctx, payloads[start:end]); err != nil {
			return stats, fmt.Errorf("re-enqueue rows %d..%d (rows not marked; safe to re-run): %w", start, end, err)
		}
	}

	if _, err := db.Exec(ctx, `
		UPDATE dead_letter_events
		SET replay_attempts = replay_attempts + 1, replay_status = 'requeued'
		WHERE id = ANY($1)
	`, ids); err != nil {
		return stats, fmt.Errorf("mark rows requeued (events already enqueued; the gate absorbs duplicates on re-run): %w", err)
	}

	stats.Requeued = len(ids)
	return stats, nil
}

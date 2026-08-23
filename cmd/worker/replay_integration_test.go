package main

// Dead-letter replay integration test (plan 1.7/1.8): the full loop
//
//	dead_letter_events → dlq.Replay re-enqueues → normal worker processing
//	→ commit → worker marks status='replayed' atomically
//
// plus the idempotency guarantee: replaying again selects nothing, and the
// (site_id, event_id) gate means even duplicate enqueues cannot double-count.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/dlq"
	"github.com/AgnivaSengupta/analytics-engine/internal/queue"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestIntegrationDeadLetterReplayFlow(t *testing.T) {
	pool, _, rdb, stream := recoverySetup(t)
	ctx := context.Background()

	pushEvents(t, rdb, stream, 3)

	// Poison the batch: a permanently failing consumer exhausts its budget
	// and dead-letters all three events.
	poisonCtx, poisonCancel := context.WithCancel(ctx)
	poisonDone := make(chan struct{})
	poison := queue.NewStreamQueue(rdb, stream,
		queue.WithGroup(recoveryTestGroup),
		queue.WithConsumer("poison-replay-worker"),
		queue.WithClaimInterval(100*time.Millisecond),
		queue.WithClaimIdleTime(300*time.Millisecond),
		queue.WithDeadLetter(streamDeadLetter(pool)),
	)
	go func() {
		defer close(poisonDone)
		_ = poison.Run(poisonCtx, func(ctx context.Context, events [][]byte) error {
			return errors.New("permanent: simulated schema drift")
		})
	}()

	waitFor(t, "events dead-lettered", func() bool {
		return countRows(t, ctx, pool, "dead_letter_events") == 3
	})
	// Fully stop the poison consumer before replaying: its draining read
	// loop would otherwise claim the re-enqueued entry and poison it again.
	poisonCancel()
	select {
	case <-poisonDone:
	case <-time.After(10 * time.Second):
		t.Fatal("poison consumer did not stop")
	}

	// The DLQ rows carry the full lifecycle metadata.
	var status, replayStatus, errorCode string
	var attempts int
	var firstFailed, lastFailed, replayedAt *time.Time
	if err := pool.QueryRow(ctx, `
		SELECT status, replay_status, error_code, attempt_count,
		       first_failed_at, last_failed_at, replayed_at
		FROM dead_letter_events LIMIT 1
	`).Scan(&status, &replayStatus, &errorCode, &attempts, &firstFailed, &lastFailed, &replayedAt); err != nil {
		t.Fatalf("read dead letter row: %v", err)
	}
	if status != "pending" || replayStatus != "never" {
		t.Fatalf("expected pending/never, got %q/%q", status, replayStatus)
	}
	if attempts != 3 {
		t.Fatalf("expected attempt_count 3, got %d", attempts)
	}
	if errorCode == "" {
		t.Fatal("error_code must be recorded")
	}
	if firstFailed == nil || lastFailed == nil {
		t.Fatal("first_failed_at and last_failed_at must be set")
	}
	if replayedAt != nil {
		t.Fatal("replayed_at must be NULL before replay")
	}

	// Healthy consumer takes over, then replay re-enqueues through the
	// normal queue.
	healthyCtx, healthyCancel := context.WithCancel(ctx)
	defer healthyCancel()
	healthy := queue.NewStreamQueue(rdb, stream,
		queue.WithGroup(recoveryTestGroup),
		queue.WithConsumer("healthy-replay-worker"),
		// Short watchdog so even an entry stranded in a foreign pending
		// list is reclaimed quickly.
		queue.WithClaimInterval(100*time.Millisecond),
		queue.WithClaimIdleTime(300*time.Millisecond),
	)
	go func() {
		_ = healthy.Run(healthyCtx, func(ctx context.Context, events [][]byte) error {
			msgs := make([]queuedMessage, len(events))
			for i, raw := range events {
				msgs[i] = queuedMessage{Raw: raw}
			}
			return processBatch(pool, msgs, nil)
		})
	}()

	producer := queue.NewStreamQueue(rdb, stream, queue.WithGroup(recoveryTestGroup))
	stats, err := dlq.Replay(ctx, pool, producer, 100, false)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if stats.Selected != 3 || stats.Requeued != 3 {
		t.Fatalf("expected 3/3 replayed, got %+v", stats)
	}

	// The worker processes the re-enqueued events, commits, and the commit
	// transaction itself flips the DLQ rows to replayed.
	waitFor(t, "events committed via replay", func() bool {
		return countRows(t, ctx, pool, "events") == 3
	})
	waitFor(t, "dead letters marked replayed", func() bool {
		return countWhere(t, ctx, pool, `status = 'replayed'`) == 3
	})

	// Idempotency part 1: a second replay run selects nothing (rows are no
	// longer pending) and cannot change any durable state.
	stats, err = dlq.Replay(ctx, pool, producer, 100, false)
	if err != nil {
		t.Fatalf("second replay: %v", err)
	}
	if stats.Selected != 0 || stats.Requeued != 0 {
		t.Fatalf("second replay must be a no-op, got %+v", stats)
	}
	if got := countRows(t, ctx, pool, "events"); got != 3 {
		t.Fatalf("expected still exactly 3 events, got %d", got)
	}

	// Idempotency part 2: even a forced duplicate enqueued NOW (simulating
	// a re-run racing a still-pending replay) writes zero rows thanks to
	// the idempotency gate — the replay push is just a normal delivery.
	if err := producer.Push(ctx, [][]byte{
		marshalMessage(t, newValidEvent(t, "evt_crash_0", "visitor_1", "session_1", "/crash/0")).Raw,
	}); err != nil {
		t.Fatalf("duplicate push: %v", err)
	}
	waitFor(t, "duplicate delivery drained", func() bool {
		return pendingCount(t, rdb, stream) == 0
	})
	if got := countRows(t, ctx, pool, "events"); got != 3 {
		t.Fatalf("duplicate replay must not double-count, got %d events", got)
	}
	if got := countRows(t, ctx, pool, "raw_events"); got != 3 {
		t.Fatalf("duplicate replay must not duplicate raw payloads, got %d", got)
	}
}

// countWhere counts dead_letter_events rows matching a predicate.
func countWhere(t *testing.T, ctx context.Context, pool *pgxpool.Pool, where string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx,
		"SELECT COUNT(*) FROM dead_letter_events WHERE "+where).Scan(&n); err != nil {
		t.Fatalf("count where %s: %v", where, err)
	}
	return n
}

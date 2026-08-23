package main

// Delivery-policy integration tests (Phase 1.5): retry classification end
// to end against real Redis + Postgres.
//
//  1. A simulated infrastructure outage (SQLSTATE 08xxx) lasting well past
//     the attempt budget must never dead-letter the valid backlog; when the
//     outage ends, the backlog drains normally.
//  2. A permanent failure must exhaust its Redis-tracked attempt budget
//     (3 deliveries) into dead_letter_events and then ack.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/queue"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestIntegrationInfraOutageDoesNotDeadLetter(t *testing.T) {
	pool, _, rdb, stream := recoverySetup(t)
	ctx := context.Background()

	pushEvents(t, rdb, stream, 3)

	outage := &atomic.Bool{}
	outage.Store(true)
	handlerCalls := &atomic.Int32{}

	consumer := queue.NewStreamQueue(rdb, stream,
		queue.WithGroup(recoveryTestGroup),
		queue.WithConsumer("outage-worker"),
		queue.WithClaimInterval(100*time.Millisecond),
		queue.WithClaimIdleTime(300*time.Millisecond),
		queue.WithDeadLetter(streamDeadLetter(pool)),
	)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_ = consumer.Run(runCtx, func(ctx context.Context, events [][]byte) error {
			handlerCalls.Add(1)
			if outage.Load() {
				return &pgconn.PgError{Code: "08006", Message: "simulated outage: database unreachable"}
			}
			msgs := make([]queuedMessage, len(events))
			for i, raw := range events {
				msgs[i] = queuedMessage{Raw: raw}
			}
			return processBatch(pool, msgs, nil)
		})
	}()

	// Outage: far more redeliveries than the 3-attempt budget, yet the
	// valid backlog must stay pending — never dead-lettered, never acked.
	waitFor(t, "at least 4 outage redeliveries", func() bool { return handlerCalls.Load() >= 4 })
	time.Sleep(300 * time.Millisecond) // let the watchdog sweep a few more times

	if got := countRows(t, ctx, pool, "dead_letter_events"); got != 0 {
		t.Fatalf("CRITICAL: transient outage dead-lettered %d events; valid backlogs must survive outages", got)
	}
	if got := countRows(t, ctx, pool, "events"); got != 0 {
		t.Fatalf("expected 0 events during outage, got %d", got)
	}
	if got := pendingCount(t, rdb, stream); got != 1 {
		t.Fatalf("entry must stay pending during outage, got %d", got)
	}

	// Recovery: the same backlog drains and commits exactly once.
	outage.Store(false)
	waitFor(t, "backlog drained after recovery", func() bool { return pendingCount(t, rdb, stream) == 0 })
	waitFor(t, "events committed after recovery", func() bool {
		return countRows(t, ctx, pool, "events") == 3
	})

	if got := countRows(t, ctx, pool, "dead_letter_events"); got != 0 {
		t.Fatalf("recovery must not dead-letter, got %d rows", got)
	}
	if calls := handlerCalls.Load(); calls < 5 {
		t.Fatalf("expected at least 5 total deliveries (4+ during outage, 1 after), got %d", calls)
	}
}

func TestIntegrationPermanentFailureExhaustsIntoDeadLetter(t *testing.T) {
	pool, _, rdb, stream := recoverySetup(t)
	ctx := context.Background()

	pushEvents(t, rdb, stream, 3)

	consumer := queue.NewStreamQueue(rdb, stream,
		queue.WithGroup(recoveryTestGroup),
		queue.WithConsumer("poison-worker"),
		queue.WithClaimInterval(100*time.Millisecond),
		queue.WithClaimIdleTime(300*time.Millisecond),
		queue.WithDeadLetter(streamDeadLetter(pool)),
	)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_ = consumer.Run(runCtx, func(ctx context.Context, events [][]byte) error {
			return errors.New("permanent batch failure: simulated schema drift")
		})
	}()

	// Delivery 1 fails (budget 3), delivery 2 fails, delivery 3 dead-letters
	// all three events and acks. Attempts are counted by Redis's PEL
	// delivery counter, not in-process state.
	waitFor(t, "events dead-lettered and entry acked", func() bool {
		return countRows(t, ctx, pool, "dead_letter_events") == 3 && pendingCount(t, rdb, stream) == 0
	})

	if got := countRows(t, ctx, pool, "events"); got != 0 {
		t.Fatalf("poisoned batch must not commit, got %d events", got)
	}

	var reason string
	var attempts int
	if err := pool.QueryRow(ctx,
		`SELECT failure_reason, attempt_count FROM dead_letter_events LIMIT 1`).Scan(&reason, &attempts); err != nil {
		t.Fatalf("read dead letter: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("expected attempt_count 3 (Redis PEL delivery count), got %d", attempts)
	}
	if !strings.HasPrefix(reason, "delivery_exhausted after 3 attempts") {
		t.Fatalf("expected delivery_exhausted reason, got %q", reason)
	}
}

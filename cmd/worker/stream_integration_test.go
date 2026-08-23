package main

// Stream-consumer integration test: exercises the commit-before-ack invariant
// against a real Redis and Postgres. Skipped unless both INTEGRATION_DB_DSN
// and INTEGRATION_REDIS_DSN are set (CI provides service containers):
//
//	INTEGRATION_DB_DSN=postgres://... INTEGRATION_REDIS_DSN=redis://localhost:6381 \
//	  go test ./cmd/worker/... -run Integration -v -count=1
//
// Scenario: a pushed entry whose handler fails stays pending with nothing in
// Postgres; a restarted consumer (same consumer name, so the own-pending
// drain reclaims it) processes it, commits, and only then acks.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/queue"
	"github.com/redis/go-redis/v9"
)

func integrationRedis(t *testing.T) *redis.Client {
	t.Helper()

	dsn := os.Getenv("INTEGRATION_REDIS_DSN")
	if dsn == "" {
		t.Skip("INTEGRATION_REDIS_DSN not set; skipping integration test")
	}

	opts, err := redis.ParseURL(dsn)
	if err != nil {
		t.Fatalf("parse redis DSN: %v", err)
	}
	client := redis.NewClient(opts)
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("ping redis: %v", err)
	}
	return client
}

// runStreamOnce runs the consumer until the handler has been invoked
// expectedCalls times, then cancels and waits for Run to return.
func runStreamOnce(t *testing.T, q *queue.StreamQueue, handler queue.BatchHandler, expectedCalls int32) error {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls atomic.Int32
	wrapped := func(ctx context.Context, events [][]byte) error {
		calls.Add(1)
		return handler(ctx, events)
	}

	done := make(chan error, 1)
	go func() { done <- q.Run(ctx, wrapped) }()

	deadline := time.After(15 * time.Second)
	for {
		if calls.Load() >= expectedCalls {
			cancel()
			select {
			case err := <-done:
				return err
			case <-time.After(10 * time.Second):
				t.Fatal("Run did not return after cancel")
			}
		}
		select {
		case <-deadline:
			t.Fatalf("handler called %d times, expected %d", calls.Load(), expectedCalls)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestIntegrationStreamConsumerAcksOnlyAfterCommit(t *testing.T) {
	pool := integrationPool(t) // throwaway Postgres database with migrations
	rdb := integrationRedis(t) // throwaway Redis
	ctx := context.Background()

	streamName := fmt.Sprintf("it_stream_%x", time.Now().UnixNano())
	consumer := queue.NewStreamQueue(rdb, streamName,
		queue.WithGroup("it-group"),
		queue.WithConsumer("it-consumer"), // stable name: run #2 reclaims run #1's pending entry
	)
	t.Cleanup(func() { _ = rdb.Del(context.Background(), streamName).Err() })

	// Push one entry: 3 valid events + 1 invalid (relative page_url).
	cases := []struct {
		id   string
		path string
		url  string
	}{
		{"evt_s1", "/posts/a", ""},
		{"evt_s2", "/posts/b", ""},
		{"evt_s3", "/posts/c", ""},
		{"evt_bad", "/broken", "not-absolute"},
	}
	var batch [][]byte
	for _, tc := range cases {
		ev := newValidEvent(t, tc.id, "visitor_1", "session_1", tc.path)
		if tc.url != "" {
			ev.PageURL = tc.url
		}
		batch = append(batch, marshalMessage(t, ev).Raw)
	}
	if err := consumer.Push(ctx, batch); err != nil {
		t.Fatalf("push: %v", err)
	}

	// Run #1: the simulated transaction fails. The entry must stay pending
	// and nothing may be written.
	handler := func(ctx context.Context, events [][]byte) error {
		return errors.New("simulated transaction failure")
	}
	if err := runStreamOnce(t, consumer, handler, 1); err != nil {
		t.Fatalf("run #1: %v", err)
	}

	pending, err := rdb.XPending(ctx, streamName, "it-group").Result()
	if err != nil {
		t.Fatalf("xpending: %v", err)
	}
	if pending.Count != 1 {
		t.Fatalf("expected 1 pending entry after failed handler, got %d", pending.Count)
	}
	if got := countRows(t, ctx, pool, "events"); got != 0 {
		t.Fatalf("expected 0 events after failed handler, got %d", got)
	}

	// Run #2: same consumer name, real pipeline. The own-pending drain
	// reclaims the entry; processBatch commits the 3 valid events,
	// dead-letters the invalid one, returns nil, and only then acks.
	commitHandler := func(ctx context.Context, events [][]byte) error {
		msgs := make([]queuedMessage, len(events))
		for i, raw := range events {
			msgs[i] = queuedMessage{Raw: raw}
		}
		return processBatch(pool, msgs, nil)
	}
	if err := runStreamOnce(t, consumer, commitHandler, 1); err != nil {
		t.Fatalf("run #2: %v", err)
	}

	if got := countRows(t, ctx, pool, "events"); got != 3 {
		t.Fatalf("expected 3 committed events, got %d", got)
	}
	if got := countRows(t, ctx, pool, "dead_letter_events"); got != 1 {
		t.Fatalf("expected 1 dead letter, got %d", got)
	}

	pending, err = rdb.XPending(ctx, streamName, "it-group").Result()
	if err != nil {
		t.Fatalf("xpending after commit: %v", err)
	}
	if pending.Count != 0 {
		t.Fatalf("entry must be acked after commit, %d still pending", pending.Count)
	}
}

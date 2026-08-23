package main

// Crash-recovery integration tests for the XAUTOCLAIM watchdog (Phase 1.4).
// Requires a live Postgres and Redis (skipped unless INTEGRATION_DB_DSN and
// INTEGRATION_REDIS_DSN are set; CI provides service containers).
//
// Each test simulates a consumer that claimed an entry and died, then proves
// the recovery watchdog reclaims it and produces exactly one durable result:
//
//  1. crash BEFORE the DB transaction  -> redelivery -> one commit
//  2. crash DURING the transaction      -> rollback  -> redelivery -> one commit
//  3. crash AFTER COMMIT, before XACK   -> redelivery -> dedup -> zero double-count

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/queue"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

const (
	recoveryTestGroup = "it-recovery-group"
	crashedConsumer   = "crashed-worker"
	recoveryConsumer  = "recovery-worker"
	// Shortened watchdog settings so tests exercise the real XAUTOCLAIM
	// path quickly; production defaults are 30s/60s.
	testClaimInterval = 100 * time.Millisecond
	testClaimIdle     = 500 * time.Millisecond
)

func recoverySetup(t *testing.T) (*pgxpool.Pool, string, *redis.Client, string) {
	t.Helper()

	pool, itDSN := integrationPoolWithDSN(t)
	rdb := integrationRedis(t)

	stream := fmt.Sprintf("it_recovery_%x", time.Now().UnixNano())
	t.Cleanup(func() { _ = rdb.Del(context.Background(), stream).Err() })

	// Create the group up front so the "crashed" consumer can claim from it.
	err := rdb.XGroupCreateMkStream(context.Background(), stream, recoveryTestGroup, "0-0").Err()
	if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
		t.Fatalf("create group: %v", err)
	}

	return pool, itDSN, rdb, stream
}

// pgxConnect opens a dedicated connection playing a doomed worker process.
func pgxConnect(t *testing.T, ctx context.Context, dsn string) *pgx.Conn {
	t.Helper()

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect doomed worker: %v", err)
	}
	return conn
}

// pushEvents publishes n valid events (one visitor, one session) as a single
// stream entry and returns the event IDs.
func pushEvents(t *testing.T, rdb *redis.Client, stream string, n int) {
	t.Helper()

	producer := queue.NewStreamQueue(rdb, stream, queue.WithGroup(recoveryTestGroup))
	var batch [][]byte
	for i := 0; i < n; i++ {
		event := newValidEvent(t, fmt.Sprintf("evt_crash_%d", i), "visitor_1", "session_1",
			fmt.Sprintf("/crash/%d", i))
		batch = append(batch, marshalMessage(t, event).Raw)
	}
	if err := producer.Push(context.Background(), batch); err != nil {
		t.Fatalf("push: %v", err)
	}
}

// crashedConsumerClaims delivers the entry to the doomed consumer, which
// then "dies": nothing under that name ever acks.
func crashedConsumerClaims(t *testing.T, rdb *redis.Client, stream string) redis.XMessage {
	t.Helper()

	res, err := rdb.XReadGroup(context.Background(), &redis.XReadGroupArgs{
		Group:    recoveryTestGroup,
		Consumer: crashedConsumer,
		Streams:  []string{stream, ">"},
		Count:    1,
	}).Result()
	if err != nil {
		t.Fatalf("crashed consumer XREADGROUP: %v", err)
	}
	if len(res) != 1 || len(res[0].Messages) != 1 {
		t.Fatalf("expected 1 claimed entry, got %+v", res)
	}
	return res[0].Messages[0]
}

// decodeClaimedEntry mirrors the producer's evN encoding to rebuild the
// worker batch from a raw stream entry.
func decodeClaimedEntry(t *testing.T, msg redis.XMessage) []queuedMessage {
	t.Helper()

	type indexed struct {
		index int
		data  []byte
	}
	var items []indexed
	for field, value := range msg.Values {
		if !strings.HasPrefix(field, "ev") {
			continue
		}
		index, err := strconv.Atoi(field[len("ev"):])
		if err != nil {
			continue
		}
		if payload, ok := value.(string); ok {
			items = append(items, indexed{index: index, data: []byte(payload)})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].index < items[j].index })

	msgs := make([]queuedMessage, len(items))
	for i, item := range items {
		msgs[i] = queuedMessage{Raw: item.data}
	}
	return msgs
}

// runRecoveryConsumer starts a live consumer under a different name whose
// XAUTOCLAIM watchdog (interval/idle shortened) reclaims the crashed
// consumer's entry. Returns the handler call counter and a stop function.
func runRecoveryConsumer(t *testing.T, rdb *redis.Client, pool *pgxpool.Pool, stream string) (*atomic.Int32, func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	consumer := queue.NewStreamQueue(rdb, stream,
		queue.WithGroup(recoveryTestGroup),
		queue.WithConsumer(recoveryConsumer),
		queue.WithClaimInterval(testClaimInterval),
		queue.WithClaimIdleTime(testClaimIdle),
	)

	var calls atomic.Int32
	handler := func(ctx context.Context, events [][]byte) error {
		calls.Add(1)
		msgs := make([]queuedMessage, len(events))
		for i, raw := range events {
			msgs[i] = queuedMessage{Raw: raw}
		}
		return processBatch(pool, msgs, nil)
	}

	go func() { _ = consumer.Run(ctx, handler) }()
	return &calls, cancel
}

func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func pendingCount(t *testing.T, rdb *redis.Client, stream string) int64 {
	t.Helper()

	pending, err := rdb.XPending(context.Background(), stream, recoveryTestGroup).Result()
	if err != nil {
		t.Fatalf("xpending: %v", err)
	}
	return pending.Count
}

func assertExactlyOnce(t *testing.T, ctx context.Context, pool *pgxpool.Pool, n int) {
	t.Helper()

	if got := countRows(t, ctx, pool, "events"); got != n {
		t.Fatalf("expected exactly %d events, got %d", n, got)
	}
	// The idempotency boundary covers derived writes too: replaying a
	// committed batch must not duplicate raw payloads.
	if got := countRows(t, ctx, pool, "raw_events"); got != n {
		t.Fatalf("expected exactly %d raw events, got %d", n, got)
	}
	if got := countRows(t, ctx, pool, "visitors"); got != 1 {
		t.Fatalf("expected 1 visitor, got %d", got)
	}
	if got := countRows(t, ctx, pool, "sessions"); got != 1 {
		t.Fatalf("expected 1 session, got %d", got)
	}
	if got := countRows(t, ctx, pool, "aggregate_work_queue"); got != n {
		t.Fatalf("expected %d aggregate work rows, got %d", n, got)
	}
	if got := countRows(t, ctx, pool, "dead_letter_events"); got != 0 {
		t.Fatalf("expected 0 dead letters, got %d", got)
	}
}

func TestIntegrationRecoveryCrashBeforeTransaction(t *testing.T) {
	pool, _, rdb, stream := recoverySetup(t)
	ctx := context.Background()

	// XREADGROUP
	//   |
	// kill -9                        <- nothing written
	pushEvents(t, rdb, stream, 3)
	crashedConsumerClaims(t, rdb, stream)

	if got := pendingCount(t, rdb, stream); got != 1 {
		t.Fatalf("expected 1 pending entry, got %d", got)
	}
	if got := countRows(t, ctx, pool, "events"); got != 0 {
		t.Fatalf("crash happened before any write; expected 0 events, got %d", got)
	}

	// Recovery: watchdog reclaims and produces exactly one durable result.
	calls, stop := runRecoveryConsumer(t, rdb, pool, stream)
	defer stop()

	waitFor(t, "entry reclaimed and acked", func() bool { return pendingCount(t, rdb, stream) == 0 })
	waitFor(t, "recovery handler ran", func() bool { return calls.Load() >= 1 })

	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 redelivery, got %d", calls.Load())
	}
	assertExactlyOnce(t, ctx, pool, 3)
}

func TestIntegrationRecoveryCrashDuringTransaction(t *testing.T) {
	pool, itDSN, rdb, stream := recoverySetup(t)
	ctx := context.Background()

	// XREADGROUP
	//   |
	// BEGIN -> partial writes -> kill -9   (no COMMIT)
	pushEvents(t, rdb, stream, 3)
	crashedConsumerClaims(t, rdb, stream)

	// A dedicated connection plays the doomed worker: it begins a real
	// transaction, writes some rows, then the process "dies" — the
	// connection closes without commit, and Postgres rolls back.
	doomed := pgxConnect(t, ctx, itDSN)
	tx, err := doomed.Begin(ctx)
	if err != nil {
		t.Fatalf("doomed begin: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO raw_events (site_id, received_at, payload, source_type)
		VALUES ('site_crash_tx', NOW(), '{"partial": true}', 'browser')`); err != nil {
		t.Fatalf("partial write: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO events (event_id, site_id, visitor_id, session_id, event_name, event_type,
			occurred_at, received_at, page_url, page_path, properties, context)
		VALUES ('evt_partial', 'site_crash_tx', 'v', 's', 'page_view', 'page',
			NOW(), NOW(), 'https://x.dev/a', '/a', '{}', '{}')`); err != nil {
		t.Fatalf("partial canonical write: %v", err)
	}
	_ = doomed.Close(context.Background()) // kill -9: no commit, no rollback call

	// Rollback verified: the doomed transaction's writes are gone.
	if got := countRows(t, ctx, pool, "events"); got != 0 {
		t.Fatalf("expected rollback: 0 canonical events, got %d", got)
	}
	if got := countRows(t, ctx, pool, "raw_events"); got != 0 {
		t.Fatalf("expected rollback: 0 raw events, got %d", got)
	}
	if got := pendingCount(t, rdb, stream); got != 1 {
		t.Fatalf("entry must still be pending, got %d", got)
	}

	// Recovery -> redelivery -> exactly one durable result.
	calls, stop := runRecoveryConsumer(t, rdb, pool, stream)
	defer stop()

	waitFor(t, "entry reclaimed and acked", func() bool { return pendingCount(t, rdb, stream) == 0 })
	waitFor(t, "recovery handler ran", func() bool { return calls.Load() >= 1 })

	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 redelivery, got %d", calls.Load())
	}
	assertExactlyOnce(t, ctx, pool, 3)
}

func TestIntegrationRecoveryCrashAfterCommitBeforeAck(t *testing.T) {
	pool, _, rdb, stream := recoverySetup(t)
	ctx := context.Background()

	// XREADGROUP -> BEGIN -> COMMIT
	//   |
	// kill -9  (no XACK: the entry stays pending forever for that consumer)
	pushEvents(t, rdb, stream, 3)
	entry := crashedConsumerClaims(t, rdb, stream)

	// The doomed consumer commits fully via the real pipeline...
	msgs := decodeClaimedEntry(t, entry)
	if err := processBatch(pool, msgs, nil); err != nil {
		t.Fatalf("doomed processBatch: %v", err)
	}
	// ...and dies before acking.
	assertExactlyOnce(t, ctx, pool, 3)
	if got := pendingCount(t, rdb, stream); got != 1 {
		t.Fatalf("committed but unacked: entry must still be pending, got %d", got)
	}

	// Recovery: XAUTOCLAIM redelivers the committed-but-unacked entry.
	// The handler runs again; the (site_id, event_id) dedup gate admits
	// zero new rows, so the durable result must not change.
	calls, stop := runRecoveryConsumer(t, rdb, pool, stream)
	defer stop()

	waitFor(t, "entry reclaimed and acked", func() bool { return pendingCount(t, rdb, stream) == 0 })
	waitFor(t, "redelivery happened", func() bool { return calls.Load() >= 1 })

	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 redelivery, got %d", calls.Load())
	}

	// THE assertion: zero double-count despite processing the batch twice.
	assertExactlyOnce(t, ctx, pool, 3)
}

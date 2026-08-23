package queue

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/metrics"
	"github.com/redis/go-redis/v9"
)

// DefaultStreamName is the Redis stream used when the stream transport is
// selected. It intentionally differs from the list key so the two transports
// never collide if a deployment switches between them.
const DefaultStreamName = "analytics_stream"

// defaultStreamMaxLen bounds stream memory: entries (batches) are trimmed
// approximately once the stream grows past this many, because Postgres — not
// Redis — is the durable store. At one entry per 500-event batch this keeps
// roughly the last 50M events addressable for redelivery.
const defaultStreamMaxLen = 100_000

// DefaultStreamGroup is the consumer group every stream worker joins.
const DefaultStreamGroup = "workers"

const (
	// defaultClaimInterval: how often the recovery watchdog runs XAUTOCLAIM.
	defaultClaimInterval = 30 * time.Second
	// defaultClaimIdleTime: an entry must be pending this long without an
	// ack before the watchdog considers its consumer dead/stuck and
	// reclaims it. Must comfortably exceed a healthy batch's total
	// processing time (claiming a batch that is merely slow causes
	// duplicate processing; idempotent writes make that safe but wasteful).
	defaultClaimIdleTime = 60 * time.Second
	// defaultMaxAttempts: deliveries of an entry failing with PERMANENT
	// (non-infrastructure) errors before it is dead-lettered and acked.
	// The count comes from Redis's per-entry PEL delivery counter, so it
	// survives consumer restarts and is shared across replicas. Attempts
	// are spaced by claimIdle (the XAUTOCLAIM reclaim cadence).
	defaultMaxAttempts = 3
)

const (
	// streamReadCount: entries per XREADGROUP. One entry carries one producer
	// batch (up to BatchSize events), so one entry per read keeps the worker
	// transaction at the same footprint as the list transport.
	streamReadCount = 1
	// streamReadBlock: how long XREADGROUP waits for new entries before
	// returning empty, letting the loop observe ctx cancellation.
	streamReadBlock = 1 * time.Second
	// claimCursorLimit bounds the cursor loop inside claimOnce against
	// pathological streams.
	claimCursorLimit = 1000
)

// streamClient is the subset of the go-redis client the stream transport
// needs. Keeping it minimal lets tests fake the transport.
type streamClient interface {
	XAdd(ctx context.Context, a *redis.XAddArgs) *redis.StringCmd
	XGroupCreateMkStream(ctx context.Context, stream, group, start string) *redis.StatusCmd
	XReadGroup(ctx context.Context, a *redis.XReadGroupArgs) *redis.XStreamSliceCmd
	XAck(ctx context.Context, stream, group string, ids ...string) *redis.IntCmd
	XAutoClaim(ctx context.Context, a *redis.XAutoClaimArgs) *redis.XAutoClaimCmd
	XPendingExt(ctx context.Context, a *redis.XPendingExtArgs) *redis.XPendingExtCmd
	XLen(ctx context.Context, key string) *redis.IntCmd
}

// StreamQueue implements Producer and BatchConsumer over a Redis Stream.
//
// Producing: each batch is one stream entry (XADD), event N stored under
// field "evN", trimmed approximately past maxLen.
//
// Consuming: XREADGROUP hands entries to a BatchHandler and an entry is
// XACKed only after the handler reports success — the commit-before-ack
// invariant. A failed handler (or a crashed process) leaves the entry in the
// group's pending-entries list for redelivery instead of losing it.
type StreamQueue struct {
	client        streamClient
	name          string
	maxLen        int64
	group         string
	consumer      string
	claimInterval time.Duration
	claimIdle     time.Duration
	maxAttempts   int64
	deadLetter    DeadLetterFunc

	// processMu serializes handler invocations between the read loop and
	// the recovery watchdog, preserving the single-writer-at-a-time
	// transaction footprint the worker is designed around.
	processMu sync.Mutex
}

var (
	_ Producer      = (*StreamQueue)(nil)
	_ BatchConsumer = (*StreamQueue)(nil)
	_ DepthReporter = (*StreamQueue)(nil)
)

// StreamOption configures a StreamQueue at construction time.
type StreamOption func(*StreamQueue)

// WithMaxLen sets the approximate trim threshold in entries (batches).
func WithMaxLen(maxLen int64) StreamOption {
	return func(q *StreamQueue) {
		q.maxLen = maxLen
	}
}

// WithGroup overrides the consumer group name (default "workers").
func WithGroup(group string) StreamOption {
	return func(q *StreamQueue) {
		q.group = group
	}
}

// WithConsumer overrides the consumer name. Consumer names identify pending
// entries inside the group; a stable name (e.g. a pod name) lets a restarted
// process reclaim its own pending entries on startup.
func WithConsumer(name string) StreamOption {
	return func(q *StreamQueue) {
		q.consumer = name
	}
}

// WithClaimInterval sets how often the XAUTOCLAIM recovery watchdog runs
// (default 30s).
func WithClaimInterval(d time.Duration) StreamOption {
	return func(q *StreamQueue) {
		q.claimInterval = d
	}
}

// WithClaimIdleTime sets how long an entry must sit pending without an ack
// before the watchdog reclaims it from its (presumed dead) consumer
// (default 60s).
func WithClaimIdleTime(d time.Duration) StreamOption {
	return func(q *StreamQueue) {
		q.claimIdle = d
	}
}

// WithMaxAttempts sets the delivery budget for permanent-class failures
// before dead-lettering (default 3). Transient infrastructure failures are
// never dead-lettered regardless of attempts.
func WithMaxAttempts(n int64) StreamOption {
	return func(q *StreamQueue) {
		if n > 0 {
			q.maxAttempts = n
		}
	}
}

// WithDeadLetter sets the sink used when a delivery's attempt budget is
// exhausted by permanent failures. Without one, exhausted entries simply
// stay pending (visible in the PEL) rather than being dropped.
func WithDeadLetter(fn DeadLetterFunc) StreamOption {
	return func(q *StreamQueue) {
		q.deadLetter = fn
	}
}

var streamConsumerSeq atomic.Uint64

// NewStreamQueue returns a stream-backed producer/consumer on the given
// client. The consumer name defaults to a unique per-process identity.
func NewStreamQueue(client redis.UniversalClient, name string, opts ...StreamOption) *StreamQueue {
	q := &StreamQueue{
		client:        client,
		name:          name,
		maxLen:        defaultStreamMaxLen,
		group:         DefaultStreamGroup,
		consumer:      fmt.Sprintf("worker-%d-%d", os.Getpid(), streamConsumerSeq.Add(1)),
		claimInterval: defaultClaimInterval,
		claimIdle:     defaultClaimIdleTime,
		maxAttempts:   defaultMaxAttempts,
	}
	for _, opt := range opts {
		opt(q)
	}
	return q
}

// Push implements Producer with the same retry policy as the list transport:
// up to three XADD attempts, each with its own fresh timeout. As with
// ListQueue.Push, the caller's ctx does not bound individual attempts so a
// canceled shutdown context cannot abort the graceful final flush.
func (q *StreamQueue) Push(ctx context.Context, events [][]byte) error {
	if len(events) == 0 {
		return nil
	}

	values := make([]any, 0, len(events)*2)
	for i, event := range events {
		values = append(values, fmt.Sprintf("ev%d", i), event)
	}

	var lastErr error
	for attempt := 1; attempt <= pushAttempts; attempt++ {
		pushCtx, cancel := context.WithTimeout(context.Background(), pushTimeout)
		lastErr = q.client.XAdd(pushCtx, &redis.XAddArgs{
			Stream: q.name,
			MaxLen: q.maxLen,
			Approx: true,
			Values: values,
		}).Err()
		cancel()
		if lastErr == nil {
			metrics.RecordRedisFlushSuccess(len(events))
			return nil
		}

		log.Printf("stream push attempt %d failed: %v", attempt, lastErr)
		time.Sleep(time.Duration(attempt) * pushBaseDelay)
	}

	metrics.RecordRedisFlushFailure(len(events))
	return fmt.Errorf("push %d events to stream %q after %d attempts: %w", len(events), q.name, pushAttempts, lastErr)
}

// EnsureGroup creates the consumer group if it does not exist. The group
// starts at "0-0" — not "$" — so entries produced before the first worker
// started are consumed rather than skipped. BUSYGROUP (group already exists)
// is not an error.
func (q *StreamQueue) EnsureGroup(ctx context.Context) error {
	err := q.client.XGroupCreateMkStream(ctx, q.name, q.group, "0-0").Err()
	if err != nil && !isBusyGroup(err) {
		return fmt.Errorf("create consumer group %q on stream %q: %w", q.group, q.name, err)
	}
	return nil
}

func isBusyGroup(err error) bool {
	return err != nil && strings.Contains(err.Error(), "BUSYGROUP")
}

func isNoGroup(err error) bool {
	return err != nil && strings.Contains(err.Error(), "NOGROUP")
}

// Run implements BatchConsumer: it consumes the stream until ctx is
// canceled, invoking handle with each entry's events and acknowledging only
// entries whose handler returned nil.
//
// On startup it first drains entries still pending for this consumer name
// (from a previous run of a process with the same name), then reads new
// entries. Entries pending under other consumer names are reclaimed by the
// watchdog (Phase 1.4, XAUTOCLAIM).
func (q *StreamQueue) Run(ctx context.Context, handle BatchHandler) error {
	if err := q.EnsureGroup(ctx); err != nil {
		return err
	}

	if err := q.drainPending(ctx, handle); err != nil {
		return err
	}

	// Recovery watchdog: reclaims entries abandoned by dead or stuck
	// consumers (crashed replicas, OOM kills, network partitions) that the
	// own-pending drain above cannot see because they sit under other
	// consumer names.
	go q.claimLoop(ctx, handle)

	log.Printf("stream consumer %q reading group %q on %q", q.consumer, q.group, q.name)
	for {
		if ctx.Err() != nil {
			return nil
		}

		streams, err := q.client.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group:    q.group,
			Consumer: q.consumer,
			Streams:  []string{q.name, ">"},
			Count:    streamReadCount,
			Block:    streamReadBlock,
		}).Result()
		if err != nil {
			if errors.Is(err, redis.Nil) {
				continue // nothing new within the block window
			}
			if ctx.Err() != nil {
				return nil
			}
			if isNoGroup(err) {
				_ = q.EnsureGroup(ctx)
				time.Sleep(pushBaseDelay)
				continue
			}
			log.Printf("stream read failed: %v", err)
			time.Sleep(pushBaseDelay)
			continue
		}

		for _, stream := range streams {
			for _, entry := range stream.Messages {
				q.processEntry(ctx, entry, handle)
			}
		}
	}
}

// drainPending reprocesses entries this consumer claimed but never acked in
// a previous run, preserving their original order.
func (q *StreamQueue) drainPending(ctx context.Context, handle BatchHandler) error {
	for {
		if ctx.Err() != nil {
			return nil
		}

		streams, err := q.client.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group:    q.group,
			Consumer: q.consumer,
			Streams:  []string{q.name, "0"},
			Count:    streamReadCount,
		}).Result()
		if err != nil {
			if errors.Is(err, redis.Nil) {
				return nil
			}
			return fmt.Errorf("read pending entries: %w", err)
		}

		claimed := 0
		for _, stream := range streams {
			for _, entry := range stream.Messages {
				claimed++
				log.Printf("reclaiming pending stream entry %s", entry.ID)
				metrics.RedeliveriesTotal.Inc()
				q.processEntry(ctx, entry, handle)
			}
		}
		if claimed == 0 {
			return nil
		}
	}
}

// claimLoop is the XAUTOCLAIM recovery watchdog. Every claimInterval it
// reclaims entries that have been pending longer than claimIdle — i.e.
// entries whose consumer died (kill -9) or hung without acking — and
// reprocesses them under this consumer.
func (q *StreamQueue) claimLoop(ctx context.Context, handle BatchHandler) {
	ticker := time.NewTicker(q.claimInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := q.claimOnce(ctx, handle); err != nil && ctx.Err() == nil {
				log.Printf("stream recovery claim failed: %v", err)
			}
		}
	}
}

// claimOnce runs one XAUTOCLAIM sweep, following the returned cursor until
// the scan completes. Reclaimed entries go through the same
// commit-before-ack path as fresh deliveries: the handler runs, and the
// entry is acked only on success. Entries whose handler keeps failing stay
// pending (now under this consumer) and are retried on later sweeps — at
// least one claimIdle apart.
func (q *StreamQueue) claimOnce(ctx context.Context, handle BatchHandler) error {
	cursor := "0-0"
	for sweep := 0; sweep < claimCursorLimit; sweep++ {
		if ctx.Err() != nil {
			return nil
		}

		messages, next, err := q.client.XAutoClaim(ctx, &redis.XAutoClaimArgs{
			Stream:   q.name,
			Group:    q.group,
			Consumer: q.consumer,
			MinIdle:  q.claimIdle,
			Start:    cursor,
			Count:    streamReadCount,
		}).Result()
		if err != nil {
			return fmt.Errorf("xautoclaim from cursor %s: %w", cursor, err)
		}

		for _, entry := range messages {
			if entry.ID == "" {
				continue // placeholder for an entry trimmed out of the stream
			}
			log.Printf("reclaiming entry %s abandoned by a stuck consumer", entry.ID)
			metrics.RedeliveriesTotal.Inc()
			q.processEntry(ctx, entry, handle)
		}

		if next == "0-0" || next == cursor && len(messages) == 0 {
			return nil
		}
		cursor = next
	}
	return nil
}

// processEntry is the commit-before-ack invariant plus the retry policy in
// one place. Failure handling, in order:
//
//  1. Transient infrastructure failure (IsTransient: 08xxx connection,
//     40xxx deadlock, 53xxx resource, 26000 stale statement, net/ctx) —
//     keep pending and retry via reclaim, FOREVER. Infrastructure outages
//     must never dead-letter a backlog of valid events.
//  2. Permanent failure below the attempt budget (tracked in Redis's PEL
//     delivery counter, so it survives restarts) — keep pending; the
//     XAUTOCLAIM cadence (claimIdle) spaces the attempts.
//  3. Permanent failure at/after the budget — dead-letter the events (the
//     payload survives for replay), then ack so the PEL does not clog. If
//     the dead-letter write itself fails, keep pending and try again.
func (q *StreamQueue) processEntry(ctx context.Context, entry redis.XMessage, handle BatchHandler) {
	q.processMu.Lock()
	defer q.processMu.Unlock()

	events := decodeStreamEntry(entry)
	if len(events) == 0 {
		// No decodable fields means the entry was not produced by our
		// producer and can never succeed; acknowledge it to keep the stream
		// moving rather than parking it forever.
		log.Printf("stream entry %s has no decodable events; acknowledging", entry.ID)
		q.ack(entry.ID)
		return
	}

	err := handle(ctx, events)
	if err == nil {
		q.ack(entry.ID)
		return
	}
	if IsTransient(err) {
		// Case 1: the events are fine, the infrastructure is not. Retry
		// until it recovers; never dead-letter.
		log.Printf("entry %s hit a transient failure (%v); will retry via reclaim", entry.ID, err)
		return
	}

	attempts := q.deliveryCount(entry.ID)
	if attempts < q.maxAttempts {
		// Case 2: permanent-class failure, budget not spent.
		log.Printf("entry %s failed permanently-class error on delivery %d/%d (%v); will retry",
			entry.ID, attempts, q.maxAttempts, err)
		return
	}

	// Case 3: budget exhausted. Persist the payload for replay, then ack.
	if q.deadLetter == nil {
		log.Printf("entry %s exhausted %d attempts (%v); no dead-letter sink configured, leaving pending",
			entry.ID, attempts, err)
		return
	}
	dlqCtx, cancel := context.WithTimeout(context.Background(), pushTimeout)
	defer cancel()
	if dlqErr := q.deadLetter(dlqCtx, entry.ID, events, attempts, err); dlqErr != nil {
		// Losing the DLQ write would lose the events; keep pending.
		log.Printf("entry %s dead-letter write failed (%v); leaving unacked", entry.ID, dlqErr)
		return
	}
	log.Printf("entry %s dead-lettered after %d attempts: %v", entry.ID, attempts, err)
	q.ack(entry.ID)
}

// deliveryCount reads the entry's delivery counter from Redis's pending
// entries list — the authoritative attempt count, shared across consumer
// restarts and replicas. Redis increments it on every delivery (fresh
// XREADGROUP and XAUTOCLAIM reclaim alike). On lookup failure, returns 0 so
// the caller conservatively retries rather than dead-lettering blind.
func (q *StreamQueue) deliveryCount(entryID string) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), pushTimeout)
	defer cancel()

	pending, err := q.client.XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: q.name,
		Group:  q.group,
		Start:  entryID,
		End:    entryID,
		Count:  1,
	}).Result()
	if err != nil || len(pending) == 0 {
		return 0
	}
	return pending[0].RetryCount
}

// ack acknowledges an entry with its own bounded context: the ack happens
// immediately after a successful commit, which is exactly when the run
// context may already be canceling (shutdown), and losing this ack would
// leave a committed batch pending forever.
func (q *StreamQueue) ack(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), pushTimeout)
	defer cancel()

	if err := q.client.XAck(ctx, q.name, q.group, id).Err(); err != nil {
		// Harmless: the entry stays pending and is re-acked on redelivery.
		log.Printf("ack for entry %s failed: %v", id, err)
	}
}

// decodeStreamEntry recovers the ordered event payloads from an entry. The
// producer stores event N under field "evN"; go-redis returns fields as a
// map, so the numeric suffix restores the batch order.
func decodeStreamEntry(entry redis.XMessage) [][]byte {
	type indexed struct {
		index int
		data  []byte
	}

	events := make([]indexed, 0, len(entry.Values))
	for field, value := range entry.Values {
		if !strings.HasPrefix(field, "ev") {
			continue
		}
		index, err := strconv.Atoi(field[len("ev"):])
		if err != nil || index < 0 {
			continue
		}
		payload, ok := value.(string)
		if !ok {
			continue
		}
		events = append(events, indexed{index: index, data: []byte(payload)})
	}

	sort.Slice(events, func(i, j int) bool { return events[i].index < events[j].index })

	batch := make([][]byte, len(events))
	for i, event := range events {
		batch[i] = event.data
	}
	return batch
}

// Depth implements DepthReporter: the number of entries in the stream
// (regardless of ack state).
func (q *StreamQueue) Depth(ctx context.Context) (int64, error) {
	return q.client.XLen(ctx, q.name).Result()
}

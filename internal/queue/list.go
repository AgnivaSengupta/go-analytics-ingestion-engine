package queue

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/metrics"
	"github.com/redis/go-redis/v9"
)

const (
	pushAttempts  = 3
	pushBaseDelay = 200 * time.Millisecond
	pushTimeout   = 5 * time.Second
)

// ListQueue implements Producer and Consumer over a plain Redis list
// (RPUSH/BLPOP). This is the original v1 transport.
//
// Delivery is at-most-once: BLPOP removes the message before the consumer
// has processed it, so a consumer crash or a failed batch loses those events.
// The stream implementation replacing it (Phase 1) acks only after commit.
type ListQueue struct {
	client redis.UniversalClient
	name   string
}

var (
	_ Producer      = (*ListQueue)(nil)
	_ Consumer      = (*ListQueue)(nil)
	_ DepthReporter = (*ListQueue)(nil)
)

// NewListQueue returns a list-backed queue on the given client. The client
// must be non-nil and connected; see InitRedis.
func NewListQueue(client redis.UniversalClient, name string) *ListQueue {
	return &ListQueue{client: client, name: name}
}

// Push implements Producer with the v1 retry policy: up to three RPush
// attempts, each with its own fresh timeout. The caller's ctx is not used to
// bound individual attempts (matching v1 behavior, where flushes were
// independent of the batcher's shutdown context).
func (q *ListQueue) Push(ctx context.Context, events [][]byte) error {
	args := make([]any, len(events))
	for i, event := range events {
		args[i] = event
	}

	var lastErr error
	for attempt := 1; attempt <= pushAttempts; attempt++ {
		pushCtx, cancel := context.WithTimeout(context.Background(), pushTimeout)
		lastErr = q.client.RPush(pushCtx, q.name, args...).Err()
		cancel()
		if lastErr == nil {
			metrics.RecordRedisFlushSuccess(len(events))
			return nil
		}

		log.Printf("queue push attempt %d failed: %v", attempt, lastErr)
		time.Sleep(time.Duration(attempt) * pushBaseDelay)
	}

	metrics.RecordRedisFlushFailure(len(events))
	return fmt.Errorf("push %d events after %d attempts: %w", len(events), pushAttempts, lastErr)
}

// Receive implements Consumer, blocking up to timeout for one message.
func (q *ListQueue) Receive(ctx context.Context, timeout time.Duration) ([]byte, error) {
	result, err := q.client.BLPop(ctx, timeout, q.name).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, ErrReceiveTimeout
		}
		return nil, err
	}
	if len(result) < 2 {
		return nil, ErrReceiveTimeout
	}
	return []byte(result[1]), nil
}

// Depth implements DepthReporter.
func (q *ListQueue) Depth(ctx context.Context) (int64, error) {
	return q.client.LLen(ctx, q.name).Result()
}

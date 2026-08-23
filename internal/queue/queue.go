package queue

import (
	"context"
	"errors"
	"time"
)

// DefaultQueueName is the queue shared by the API producers and the worker
// consumers. Phase 1 keeps a single queue; the name is centralized here so
// the list and stream implementations cannot drift apart.
const DefaultQueueName = "analytics_queue"

// ErrReceiveTimeout is returned by Consumer.Receive when no message arrived
// within the timeout. Implementations translate provider-specific empty
// results (e.g. redis.Nil) to this error so consumers stay transport-agnostic.
var ErrReceiveTimeout = errors.New("queue: receive timed out")

// Producer delivers serialized events to the queue. Implementations must be
// safe for concurrent use.
type Producer interface {
	// Push delivers a batch of serialized events. A nil return means the
	// whole batch was accepted; a non-nil return means the whole batch may
	// be retried (batches are the unit of delivery).
	Push(ctx context.Context, events [][]byte) error
}

// Consumer receives serialized events from the queue.
type Consumer interface {
	// Receive blocks for at most timeout waiting for one message and returns
	// the serialized event. It returns ErrReceiveTimeout if nothing arrived
	// in time; other errors are transient and the caller should retry.
	Receive(ctx context.Context, timeout time.Duration) ([]byte, error)
}

// BatchHandler processes one batch of raw events claimed from the queue.
//
// Returning nil means every event in the batch is durably handled — stored,
// or dead-lettered — and the delivery may be acknowledged. Returning an
// error means the batch is NOT durably handled and must NOT be acknowledged.
//
// This is the commit-before-ack contract: transports invoke the handler and
// only acknowledge once it reports success, so a failed or crashed consumer
// leaves its messages pending for redelivery instead of losing them.
type BatchHandler func(ctx context.Context, events [][]byte) error

// BatchConsumer claims batches and hands them to a BatchHandler,
// acknowledging only after the handler succeeds.
type BatchConsumer interface {
	Run(ctx context.Context, handle BatchHandler) error
}

// DeadLetterFunc persists a delivery whose attempt budget is exhausted so
// the entry can be acknowledged without losing the events. Returning an
// error keeps the entry pending (it will be retried).
type DeadLetterFunc func(ctx context.Context, entryID string, events [][]byte, attempts int64, err error) error

// DepthReporter is implemented by queues that can report their backlog.
// Used by the API's /health endpoint.
type DepthReporter interface {
	Depth(ctx context.Context) (int64, error)
}

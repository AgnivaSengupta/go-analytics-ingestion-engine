package queue

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// recordingProducer captures batches pushed by the batcher without any
// transport, so flush behavior is testable without Redis.
type recordingProducer struct {
	mu      sync.Mutex
	batches []int
	pushed  chan int
	err     error
}

func newRecordingProducer() *recordingProducer {
	return &recordingProducer{pushed: make(chan int, 64)}
}

func (p *recordingProducer) Push(ctx context.Context, events [][]byte) error {
	p.mu.Lock()
	p.batches = append(p.batches, len(events))
	p.mu.Unlock()
	p.pushed <- len(events)
	return p.err
}

func (p *recordingProducer) total() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for _, n := range p.batches {
		total += n
	}
	return total
}

func waitForTotal(t *testing.T, p *recordingProducer, want int) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for p.total() < want {
		select {
		case <-p.pushed:
		case <-deadline:
			t.Fatalf("flushed only %d/%d events (batches so far: %v)", p.total(), want, p.snapshot())
		}
	}
}

func (p *recordingProducer) snapshot() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.batches...)
}

func eventsOfSize(n int) [][]byte {
	events := make([][]byte, n)
	for i := range events {
		events[i] = []byte(fmt.Sprintf("evt-%d", i))
	}
	return events
}

func TestStartBatcherFlushesOnBatchSize(t *testing.T) {
	producer := newRecordingProducer()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartBatcher(ctx, producer)

	if n, ok := EnqueueBatch(eventsOfSize(BatchSize)); !ok || n != BatchSize {
		t.Fatalf("EnqueueBatch = (%d, %v), want (%d, true)", n, ok, BatchSize)
	}

	// The flush may split across the size and interval triggers; what
	// matters is that every event reaches the producer exactly once.
	waitForTotal(t, producer, BatchSize)
	if got := producer.total(); got != BatchSize {
		t.Fatalf("expected exactly %d events pushed, got %d", BatchSize, got)
	}
}

func TestStartBatcherFlushesOnInterval(t *testing.T) {
	producer := newRecordingProducer()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartBatcher(ctx, producer)

	if _, ok := EnqueueBatch(eventsOfSize(3)); !ok {
		t.Fatal("expected enqueue to succeed")
	}

	select {
	case n := <-producer.pushed:
		if n != 3 {
			t.Fatalf("expected interval flush of 3 events, got %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no interval flush within 2s")
	}
}

func TestStartBatcherFlushesRemainderOnShutdown(t *testing.T) {
	producer := newRecordingProducer()
	ctx, cancel := context.WithCancel(context.Background())
	StartBatcher(ctx, producer)

	if _, ok := EnqueueBatch(eventsOfSize(2)); !ok {
		t.Fatal("expected enqueue to succeed")
	}

	cancel()

	// Either the interval trigger or the shutdown path flushes the pair;
	// both are acceptable, losing them is not.
	waitForTotal(t, producer, 2)
}

func TestEnqueueBatchBackpressure(t *testing.T) {
	// No StartBatcher: nothing drains the channel, so capacity is exact.
	t.Run("rejects when insufficient capacity", func(t *testing.T) {
		EventChan = make(chan []byte, 5)
		defer func() { EventChan = nil }()

		if _, ok := EnqueueBatch(eventsOfSize(4)); !ok {
			t.Fatal("expected first batch to fit")
		}
		if _, ok := EnqueueBatch(eventsOfSize(3)); ok {
			t.Fatal("expected batch exceeding remaining capacity to be rejected")
		}
	})

	t.Run("accepts exact fit", func(t *testing.T) {
		EventChan = make(chan []byte, 5)
		defer func() { EventChan = nil }()

		if _, ok := EnqueueBatch(eventsOfSize(5)); !ok {
			t.Fatal("expected exact-fit batch to be accepted")
		}
	})

	t.Run("rejects oversized batch even on empty buffer", func(t *testing.T) {
		EventChan = make(chan []byte, 5)
		defer func() { EventChan = nil }()

		if _, ok := EnqueueBatch(eventsOfSize(6)); ok {
			t.Fatal("expected batch larger than buffer capacity to be rejected")
		}
	})
}

func TestEnqueueBatchFailsBeforeStart(t *testing.T) {
	EventChan = nil
	defer func() { EventChan = nil }()

	if _, ok := EnqueueBatch(eventsOfSize(1)); ok {
		t.Fatal("expected enqueue to fail when batcher is not started")
	}
}

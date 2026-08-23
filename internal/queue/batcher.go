package queue

import (
	"context"
	"log"
	"sync"
	"time"
)

const (
	BatchSize    = 500
	PushInterval = 100 * time.Millisecond
	BufferLimit  = 10000
)

var EventChan chan []byte
var enqueueMu sync.Mutex

// StartBatcher starts the in-process event buffer that flushes to the given
// Producer in batches of BatchSize or every PushInterval, whichever comes
// first. The buffer holds up to BufferLimit events; EnqueueBatch rejects
// (backpressure) when capacity is insufficient. The batcher flushes any
// remaining events when ctx is canceled.
func StartBatcher(ctx context.Context, producer Producer) {
	EventChan = make(chan []byte, BufferLimit)

	go func() {
		log.Println("Batcher started..")

		var batch [][]byte
		ticker := time.NewTicker(PushInterval)
		defer ticker.Stop()

		for {
			select {
			case event := <-EventChan:
				batch = append(batch, event)

				if len(batch) >= BatchSize {
					flush(producer, batch)
					batch = nil
				}

			case <-ticker.C:
				if len(batch) > 0 {
					flush(producer, batch)
					batch = nil
				}

			case <-ctx.Done():
				// Graceful shutdown: drain anything still buffered in the
				// channel, then flush. (v1 dropped events that were still
				// sitting in EventChan here.)
				for {
					select {
					case event := <-EventChan:
						batch = append(batch, event)
					default:
						if len(batch) > 0 {
							flush(producer, batch)
						}
						return
					}
				}
			}
		}
	}()
}

func flush(producer Producer, batch [][]byte) {
	// Deliberately not the shutdown context: implementations bound each push
	// attempt with their own timeout, and a canceled ctx would abort the
	// graceful final flush.
	if err := producer.Push(context.Background(), batch); err != nil {
		log.Printf("❌ Failed to flush batch of %d events to queue: %v", len(batch), err)
	}
}

func EnqueueBatch(events [][]byte) (int, bool) {
	if EventChan == nil {
		return 0, false
	}

	enqueueMu.Lock()
	defer enqueueMu.Unlock()

	if cap(EventChan)-len(EventChan) < len(events) {
		return 0, false
	}

	for _, event := range events {
		EventChan <- event
	}

	return len(events), true
}

func BufferDepth() int {
	if EventChan == nil {
		return 0
	}

	return len(EventChan)
}

func BufferCapacity() int {
	if EventChan == nil {
		return BufferLimit
	}

	return cap(EventChan)
}

// RedisQueueDepth reports the list-queue backlog for /health. Retained as a
// package function because the API server has no other handle on the queue.
func RedisQueueDepth(ctx context.Context) (int64, error) {
	if Client == nil {
		return 0, nil
	}

	return NewListQueue(Client, DefaultQueueName).Depth(ctx)
}

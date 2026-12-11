package ingest

import (
	"context"
	"log"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/events"
)

// writer is the part of events.Store the flusher needs (a seam for tests).
type writer interface {
	Write(ctx context.Context, rows []events.Row) error
	DeleteBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

// Flusher is the only goroutine that writes events. It drains the ring
// every Interval, or sooner when the ring reaches its wake-up size.
type Flusher struct {
	Ring      *Ring[events.Row]
	Store     writer
	BatchSize int
	Interval  time.Duration
	Retention time.Duration // 0 keeps events forever
}

// Run flushes until ctx is canceled, then drains whatever is left.
// shortcut: events still in the ring are lost on kill -9 (at most ~Interval of traffic); add a disk spill file if that matters.
func (f *Flusher) Run(ctx context.Context) {
	buf := make([]events.Row, f.BatchSize)
	tick := time.NewTicker(f.Interval)
	defer tick.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	f.prune(ctx)

	for {
		select {
		case <-ctx.Done():
			f.drainAll(buf)
			return
		case <-tick.C:
		case <-f.Ring.Ready():
		case <-prune.C:
			f.prune(ctx)
			continue
		}
		for {
			n := f.Ring.Drain(buf)
			if n == 0 {
				break
			}
			f.writeUntilDone(ctx, buf[:n])
			if n < len(buf) {
				break
			}
		}
	}
}

// writeUntilDone retries a batch with backoff until it is stored. While it
// retries the ring fills up and ingest answers 503, so nothing is dropped
// silently. On shutdown the remaining attempts are handled by drainAll.
func (f *Flusher) writeUntilDone(ctx context.Context, rows []events.Row) {
	backoff := 100 * time.Millisecond
	for {
		err := f.Store.Write(context.Background(), rows)
		if err == nil {
			return
		}
		log.Printf("flush %d events failed, retrying in %s: %v", len(rows), backoff, err)
		select {
		case <-ctx.Done():
			f.finalWrite(rows)
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (f *Flusher) drainAll(buf []events.Row) {
	for {
		n := f.Ring.Drain(buf)
		if n == 0 {
			return
		}
		f.finalWrite(buf[:n])
	}
}

// finalWrite is used during shutdown: a few quick attempts, then give up loudly.
func (f *Flusher) finalWrite(rows []events.Row) {
	for attempt := 1; attempt <= 3; attempt++ {
		if err := f.Store.Write(context.Background(), rows); err == nil {
			return
		} else if attempt == 3 {
			log.Printf("shutdown: LOST %d events, store write failed: %v", len(rows), err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (f *Flusher) prune(ctx context.Context) {
	if f.Retention <= 0 {
		return
	}
	n, err := f.Store.DeleteBefore(ctx, time.Now().Add(-f.Retention))
	if err != nil {
		log.Printf("retention delete failed: %v", err)
	} else if n > 0 {
		log.Printf("retention: deleted %d events older than %s", n, f.Retention)
	}
}

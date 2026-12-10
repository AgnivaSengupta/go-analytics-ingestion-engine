package ingest

import "sync"

// Ring is a fixed-size FIFO buffer allocated once. Many producers push
// whole batches; one consumer drains. head and tail only grow; a slot's
// index is counter & mask, so capacity is always a power of two.
type Ring[T any] struct {
	mu         sync.Mutex
	buf        []T
	mask       uint64
	head, tail uint64 // head = next write, tail = next read, len = head - tail
	wakeAt     uint64
	ready      chan struct{}
}

// NewRing allocates a ring holding at least capacity items. Ready() fires
// once the ring holds wakeAt or more items.
func NewRing[T any](capacity, wakeAt int) *Ring[T] {
	n := uint64(1)
	for n < uint64(capacity) {
		n <<= 1
	}
	return &Ring[T]{buf: make([]T, n), mask: n - 1, wakeAt: uint64(wakeAt), ready: make(chan struct{}, 1)}
}

// PushBatch stores all items or none. It returns false when there is not
// enough free space, so callers can reject the whole request.
func (r *Ring[T]) PushBatch(items []T) bool {
	r.mu.Lock()
	if uint64(len(items)) > uint64(len(r.buf))-(r.head-r.tail) {
		r.mu.Unlock()
		return false
	}
	for i := range items {
		r.buf[(r.head+uint64(i))&r.mask] = items[i]
	}
	r.head += uint64(len(items))
	full := r.head-r.tail >= r.wakeAt
	r.mu.Unlock()

	if full {
		select {
		case r.ready <- struct{}{}:
		default: // a wake-up is already pending
		}
	}
	return true
}

// Drain moves up to len(dst) of the oldest items into dst and returns how
// many it moved. Drained slots are zeroed so the ring keeps no references.
func (r *Ring[T]) Drain(dst []T) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := min(uint64(len(dst)), r.head-r.tail)
	var zero T
	for i := uint64(0); i < n; i++ {
		slot := (r.tail + i) & r.mask
		dst[i] = r.buf[slot]
		r.buf[slot] = zero
	}
	r.tail += n
	return int(n)
}

func (r *Ring[T]) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return int(r.head - r.tail)
}

func (r *Ring[T]) Cap() int { return len(r.buf) }

// Ready fires when the ring reaches its wake-up size.
func (r *Ring[T]) Ready() <-chan struct{} { return r.ready }

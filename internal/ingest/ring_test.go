package ingest

import (
	"sync"
	"testing"
)

func TestRingRoundsUpToPowerOfTwo(t *testing.T) {
	if c := NewRing[int](5, 1).Cap(); c != 8 {
		t.Fatalf("want cap 8, got %d", c)
	}
}

func TestRingWraparoundKeepsFIFO(t *testing.T) {
	r := NewRing[int](4, 100)
	dst := make([]int, 4)
	next, want := 0, 0
	// Push 3, drain 2, repeatedly: head and tail cross the slice end many times.
	for round := 0; round < 50; round++ {
		if !r.PushBatch([]int{next, next + 1}) {
			t.Fatalf("round %d: push rejected with len %d", round, r.Len())
		}
		next += 2
		n := r.Drain(dst[:2])
		for _, v := range dst[:n] {
			if v != want {
				t.Fatalf("round %d: got %d, want %d", round, v, want)
			}
			want++
		}
	}
}

func TestRingRejectsOversizedBatchWhole(t *testing.T) {
	r := NewRing[int](4, 100)
	if !r.PushBatch([]int{1, 2, 3}) {
		t.Fatal("first push must fit")
	}
	if r.PushBatch([]int{4, 5}) {
		t.Fatal("batch larger than free space must be rejected")
	}
	if r.Len() != 3 {
		t.Fatalf("rejected batch must leave ring unchanged, len %d", r.Len())
	}
	dst := make([]int, 4)
	if n := r.Drain(dst); n != 3 || dst[0] != 1 || dst[2] != 3 {
		t.Fatalf("drain after reject: %d %v", n, dst)
	}
}

func TestRingReadySignal(t *testing.T) {
	r := NewRing[int](8, 3)
	r.PushBatch([]int{1, 2})
	select {
	case <-r.Ready():
		t.Fatal("must not fire below wakeAt")
	default:
	}
	r.PushBatch([]int{3})
	select {
	case <-r.Ready():
	default:
		t.Fatal("must fire at wakeAt")
	}
}

// Many producers, one drainer: every item arrives exactly once.
func TestRingConcurrentNoLossNoDup(t *testing.T) {
	const producers, perProducer, batch = 8, 5000, 5
	r := NewRing[int](64, 1)
	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			items := make([]int, batch)
			for i := 0; i < perProducer; i += batch {
				for j := range items {
					items[j] = p*perProducer + i + j
				}
				for !r.PushBatch(items) { // full: wait for the drainer
				}
			}
		}(p)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	seen := make([]bool, producers*perProducer)
	dst := make([]int, 16)
	total := 0
	for total < len(seen) {
		n := r.Drain(dst)
		for _, v := range dst[:n] {
			if seen[v] {
				t.Fatalf("duplicate %d", v)
			}
			seen[v] = true
		}
		total += n
	}
	<-done
	if r.Len() != 0 {
		t.Fatalf("leftover items: %d", r.Len())
	}
}

func BenchmarkRingPush(b *testing.B) {
	type row struct{ a, b, c string }
	r := NewRing[row](1<<16, 1<<20)
	items := []row{{"site", "visitor", "/path"}}
	dst := make([]row, 1<<16)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if !r.PushBatch(items) {
			r.Drain(dst)
		}
	}
}

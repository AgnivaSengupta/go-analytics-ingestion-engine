package sketch

import (
	"bytes"
	"math/rand"
	"testing"
)

func mustBytes(t *testing.T, h *HyperLogLog) []byte {
	t.Helper()
	b, err := h.MarshalBinary()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func TestEstimateErrorBoundAt1M(t *testing.T) {
	h := New()
	for i := 0; i < 1_000_000; i++ {
		h.Add(Hash64("visitor-" + itoa(i)))
	}

	est := h.Estimate()
	err := float64(est-1_000_000) / 10_000.0 // percent
	if err < 0 {
		err = -err
	}
	if err > 2.5 {
		t.Fatalf("estimate error %.2f%% exceeds 2.5%% bound (estimated %d)", err, est)
	}
	t.Logf("1M uniques -> estimated %d (%.2f%% error)", est, err)
}

func TestSmallCardinalitiesAccurate(t *testing.T) {
	cases := []int{1, 10, 100, 1_000, 10_000, 100_000}
	for _, n := range cases {
		h := New()
		for i := 0; i < n; i++ {
			h.Add(Hash64("v" + itoa(i)))
		}
		est := int(h.Estimate())
		tolerance := n/10 + 2 // 10% + slack for tiny n
		if est < n-tolerance || est > n+tolerance {
			t.Fatalf("n=%d: estimate %d outside ±%d", n, est, tolerance)
		}
	}
}

func TestDuplicateAddIsIdempotent(t *testing.T) {
	once := New()
	for i := 0; i < 10_000; i++ {
		once.Add(Hash64("v" + itoa(i)))
	}

	many := New()
	for round := 0; round < 7; round++ {
		for i := 0; i < 10_000; i++ {
			many.Add(Hash64("v" + itoa(i)))
		}
	}

	if !bytes.Equal(mustBytes(t, once), mustBytes(t, many)) {
		t.Fatal("adding the same elements repeatedly must produce identical sketches")
	}
	if once.Estimate() != many.Estimate() {
		t.Fatal("duplicate adds must not change the estimate")
	}
}

func TestMergeAssociativeAndCommutative(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	build := func(seed int64, n int) *HyperLogLog {
		r := rand.New(rand.NewSource(seed))
		h := New()
		for i := 0; i < n; i++ {
			h.Add(r.Uint64())
		}
		return h
	}
	_ = rng

	a, b, c := build(1, 5_000), build(2, 5_000), build(3, 5_000)

	// (a∪b)∪c == a∪(b∪c)
	left := a.Merged(b).Merged(c)
	right := b.Merged(c).Merged(a) // also exercises commutativity
	if !bytes.Equal(mustBytes(t, left), mustBytes(t, right)) {
		t.Fatal("merge must be associative and commutative")
	}
}

func TestMergeIndependentOfBatchSplit(t *testing.T) {
	// The same multiset added in one sketch vs split across three must
	// merge to identical bytes — the property the batch writer relies on.
	var hashes []uint64
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 30_000; i++ {
		hashes = append(hashes, r.Uint64())
	}

	whole := New()
	for _, x := range hashes {
		whole.Add(x)
	}

	split := New()
	for _, part := range [][]uint64{hashes[:10_000], hashes[10_000:20_000], hashes[20_000:]} {
		partHLL := New()
		for _, x := range part {
			partHLL.Add(x)
		}
		split.Merge(partHLL)
	}

	if !bytes.Equal(mustBytes(t, whole), mustBytes(t, split)) {
		t.Fatal("merged sketch must not depend on how elements were batched")
	}
}

func TestMergeIdempotent(t *testing.T) {
	a := New()
	for i := 0; i < 5_000; i++ {
		a.Add(Hash64("x" + itoa(i)))
	}
	single := a.Clone()
	single.Merge(a)
	if !bytes.Equal(mustBytes(t, single), mustBytes(t, a)) {
		t.Fatal("merging a sketch into itself must be a no-op (redelivery safety)")
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	h := New()
	for i := 0; i < 20_000; i++ {
		h.Add(Hash64("rt-" + itoa(i)))
	}

	raw, err := h.MarshalBinary()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if len(raw) != marshalSize {
		t.Fatalf("encoded size %d, want %d", len(raw), marshalSize)
	}

	var decoded HyperLogLog
	if err := decoded.UnmarshalBinary(raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !bytes.Equal(mustBytes(t, &decoded), raw) {
		t.Fatal("round-trip must reproduce identical bytes")
	}
	if decoded.Estimate() != h.Estimate() {
		t.Fatal("round-trip must preserve the estimate")
	}

	if err := decoded.UnmarshalBinary(raw[:10]); err == nil {
		t.Fatal("truncated input must fail")
	}
	if err := decoded.UnmarshalBinary(append([]byte{9, Precision}, raw[2:]...)); err == nil {
		t.Fatal("unknown version must fail")
	}
}

func TestEmptySketch(t *testing.T) {
	h := New()
	if got := h.Estimate(); got != 0 {
		t.Fatalf("empty sketch estimate = %d, want 0", got)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

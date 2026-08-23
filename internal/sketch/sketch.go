// Package sketch implements a dense HyperLogLog cardinality estimator.
//
// HyperLogLog sketches are mergeable: the union of two sets' sketches is
// the per-register max, independent of how the inputs were split across
// workers or batches. That property is what lets the V2 write path store
// ONE visitors_hll per aggregate row and get correct unique-visitor counts
// over any time range by merging sketches, instead of storing and summing
// per-bucket scalar counts (which is wrong for uniques).
//
// Configuration: precision 12 (4,096 registers) × 6 bits, packed densely
// into 3,072 bytes. Theoretical standard error 1.04/√4096 ≈ 1.63%;
// empirically within ±2.5% at 1M uniques (tested). Registers hold ranks
// up to 53, well inside the 6-bit range.
package sketch

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math"
)

const (
	// Precision is log2 of the register count (4,096 registers).
	Precision = 12
	registers = 1 << Precision
	// rankMax is the largest representable rank: 52 value bits + 1.
	rankMax = 53

	// marshalSize = version + precision + packed registers.
	marshalSize = 2 + (registers*6+7)/8

	alpha = 0.7213 / (1 + 1.079/float64(registers)) // valid for m >= 128
)

// HyperLogLog is a dense HLL sketch. Methods are not goroutine-safe; each
// writer owns its batch-local sketch, and readers own merged copies.
type HyperLogLog struct {
	// packed 6-bit registers, MSB-first: register i occupies bits
	// [6i, 6i+6) counting from the most significant bit of the array.
	packed [marshalSize - 2]byte
}

// New returns an empty sketch.
func New() *HyperLogLog { return &HyperLogLog{} }

// Hash64 returns a uniformly distributed 64-bit hash of s: FNV-1a followed
// by the murmur3 64-bit finalizer. The finalizer is essential — raw FNV
// over short sequential strings shares its HIGH bits (which select the HLL
// register), collapsing distinct visitors into one register.
func Hash64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return mix64(h.Sum64())
}

func mix64(z uint64) uint64 {
	z ^= z >> 33
	z *= 0xff51afd7ed558ccd
	z ^= z >> 33
	z *= 0xc4ceb9fe1a85ec53
	z ^= z >> 33
	return z
}

// Add records one element identified by a 64-bit hash.
func (h *HyperLogLog) Add(hash uint64) {
	index := hash >> (64 - Precision) // top 12 bits pick the register
	remaining := hash << Precision    // low 52 bits determine the rank

	rank := uint8(1)
	for remaining&(1<<63) == 0 && rank < rankMax {
		rank++
		remaining <<= 1
	}

	if r := h.register(int(index)); r < rank {
		h.setRegister(int(index), rank)
	}
}

// register reads the 6-bit register at index.
func (h *HyperLogLog) register(index int) uint8 {
	offset := (index * 6) % 8
	byte0 := (index * 6) / 8

	if offset <= 2 { // entirely within byte0
		return h.packed[byte0] >> (2 - offset) & 0x3F
	}
	// Spans byte0 (high bits) and byte0+1 (low bits).
	lowBitsInFirst := uint(8 - offset)
	highBitsInSecond := 6 - lowBitsInFirst
	return (h.packed[byte0]&byte((1<<lowBitsInFirst)-1))<<highBitsInSecond |
		h.packed[byte0+1]>>(8-highBitsInSecond)
}

// setRegister writes the 6-bit register at index. value must fit in 6 bits.
func (h *HyperLogLog) setRegister(index int, value uint8) {
	offset := (index * 6) % 8
	byte0 := (index * 6) / 8

	if offset <= 2 { // entirely within byte0
		shift := uint(2 - offset)
		mask := byte(0x3F << shift)
		h.packed[byte0] = h.packed[byte0]&^mask | value<<shift
		return
	}
	lowBitsInFirst := uint(8 - offset)
	highBitsInSecond := 6 - lowBitsInFirst

	firstMask := byte((1 << lowBitsInFirst) - 1)
	// Top highBitsInSecond bits of the second byte. NB: the shift is by
	// highBitsInSecond, not 8-highBitsInSecond — a top-N-bits mask is
	// 0xFF<<(8-N); getting this wrong clobbers the neighboring register.
	secondMask := byte(0xFF << (8 - highBitsInSecond))

	h.packed[byte0] = h.packed[byte0]&^firstMask | (value>>highBitsInSecond)&firstMask
	h.packed[byte0+1] = h.packed[byte0+1]&^secondMask | value<<(8-highBitsInSecond)&secondMask
}

// Estimate returns the approximate number of distinct elements added.
func (h *HyperLogLog) Estimate() uint64 {
	z := 0.0
	zeros := 0
	for i := 0; i < registers; i++ {
		r := h.register(i)
		if r == 0 {
			zeros++
		}
		z += math.Pow(2, -float64(r))
	}

	raw := alpha * float64(registers) * float64(registers) / z

	// Small-range correction: linear counting is near-exact while the
	// sketch is still sparse.
	if raw <= 2.5*float64(registers) && zeros > 0 {
		return uint64(float64(registers) * math.Log(float64(registers)/float64(zeros)))
	}
	return uint64(raw)
}

// Merge folds other into h (per-register max). Merging is commutative,
// associative, and idempotent — safe under at-least-once redelivery.
func (h *HyperLogLog) Merge(other *HyperLogLog) {
	for i := 0; i < registers; i++ {
		if o := other.register(i); o > h.register(i) {
			h.setRegister(i, o)
		}
	}
}

// Merged returns the union of h and other as a new sketch.
func (h *HyperLogLog) Merged(other *HyperLogLog) *HyperLogLog {
	out := h.Clone()
	out.Merge(other)
	return out
}

// Clone returns a deep copy.
func (h *HyperLogLog) Clone() *HyperLogLog {
	out := New()
	out.packed = h.packed
	return out
}

// MarshalBinary encodes the sketch: version, precision, packed registers.
func (h *HyperLogLog) MarshalBinary() ([]byte, error) {
	buf := make([]byte, marshalSize)
	buf[0] = 1 // version
	buf[1] = Precision
	copy(buf[2:], h.packed[:])
	return buf, nil
}

// UnmarshalBinary decodes a sketch produced by MarshalBinary.
func (h *HyperLogLog) UnmarshalBinary(data []byte) error {
	if len(data) != marshalSize {
		return fmt.Errorf("sketch: expected %d bytes, got %d", marshalSize, len(data))
	}
	if data[0] != 1 {
		return errors.New("sketch: unsupported version")
	}
	if data[1] != Precision {
		return fmt.Errorf("sketch: precision mismatch (%d != %d)", data[1], Precision)
	}
	copy(h.packed[:], data[2:])
	return nil
}

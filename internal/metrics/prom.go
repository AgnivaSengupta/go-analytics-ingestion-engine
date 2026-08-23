package metrics

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// A purpose-built Prometheus text-format registry (Phase 5.7 may swap in
// the official client library if needs grow). Metrics are package-level
// singletons, matching the style of the JSON counters in metrics.go; each
// process (api, worker) exposes its own instance and an aggregator scrapes
// them.

type metric interface {
	writeTo(b *strings.Builder)
}

var (
	registryMu sync.Mutex
	registry   []metric
)

func register[T metric](m T) T {
	registryMu.Lock()
	registry = append(registry, m)
	registryMu.Unlock()
	return m
}

// Counter is a monotonically increasing value.
type Counter struct {
	name string
	help string
	v    atomic.Int64
}

func NewCounter(name, help string) *Counter {
	return register(&Counter{name: name, help: help})
}

func (c *Counter) Add(delta int64) { c.v.Add(delta) }
func (c *Counter) Inc()            { c.v.Add(1) }
func (c *Counter) Value() int64    { return c.v.Load() }

func (c *Counter) writeTo(b *strings.Builder) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s counter\n%s %d\n", c.name, c.help, c.name, c.name, c.v.Load())
}

// Gauge is a value that can go up and down.
type Gauge struct {
	name string
	help string
	v    atomic.Int64 // float64 bits
}

func NewGauge(name, help string) *Gauge {
	return register(&Gauge{name: name, help: help})
}

func (g *Gauge) Set(v float64) { g.v.Store(int64(f64bits(v))) }
func (g *Gauge) Value() float64 {
	return f64frombits(g.v.Load())
}

func (g *Gauge) writeTo(b *strings.Builder) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s gauge\n%s %g\n", g.name, g.help, g.name, g.name, g.Value())
}

// Histogram counts observations into fixed buckets.
type Histogram struct {
	name    string
	help    string
	buckets []float64 // upper bounds, ascending; +Inf implied
	counts  []atomic.Int64
	count   atomic.Int64
	sum     atomic.Int64 // float64 bits
}

func NewHistogram(name, help string, buckets []float64) *Histogram {
	sorted := append([]float64(nil), buckets...)
	sort.Float64s(sorted)
	h := &Histogram{name: name, help: help, buckets: sorted, counts: make([]atomic.Int64, len(sorted))}
	return register(h)
}

func (h *Histogram) Observe(v float64) {
	h.count.Add(1)
	h.sum.Store(int64(f64bits(v + h.Sum())))
	for i, upper := range h.buckets {
		if v <= upper {
			h.counts[i].Add(1)
			return
		}
	}
	// above every finite bucket: nothing (the +Inf line covers it)
}

func (h *Histogram) Sum() float64 { return f64frombits(h.sum.Load()) }

func (h *Histogram) writeTo(b *strings.Builder) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s histogram\n", h.name, h.help, h.name)
	cumulative := int64(0)
	for i, upper := range h.buckets {
		cumulative += h.counts[i].Load()
		fmt.Fprintf(b, "%s_bucket{le=\"%g\"} %d\n", h.name, upper, cumulative)
	}
	fmt.Fprintf(b, "%s_bucket{le=\"+Inf\"} %d\n", h.name, h.count.Load())
	fmt.Fprintf(b, "%s_sum %g\n%s_count %d\n", h.name, h.Sum(), h.name, h.count.Load())
}

// Render emits all registered metrics in the Prometheus text exposition
// format.
func Render() string {
	registryMu.Lock()
	ms := append([]metric(nil), registry...)
	registryMu.Unlock()

	var b strings.Builder
	for _, m := range ms {
		m.writeTo(&b)
	}
	return b.String()
}

// secondsBuckets covers sub-millisecond batch work through multi-second
// transactions.
var secondsBuckets = []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

func f64bits(v float64) int64     { return int64(math.Float64bits(v)) }
func f64frombits(b int64) float64 { return math.Float64frombits(uint64(b)) }

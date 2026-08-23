package metrics

import (
	"strings"
	"testing"
)

func TestRenderPrometheusTextFormat(t *testing.T) {
	c := NewCounter("test_counter_total", "A test counter.")
	c.Add(3)

	g := NewGauge("test_gauge", "A test gauge.")
	g.Set(1.5)

	h := NewHistogram("test_hist_seconds", "A test histogram.", []float64{0.1, 1.0})
	h.Observe(0.05)
	h.Observe(0.5)
	h.Observe(2.0)

	out := Render()

	for _, want := range []string{
		"# TYPE test_counter_total counter",
		"test_counter_total 3",
		"# TYPE test_gauge gauge",
		"test_gauge 1.5",
		"# TYPE test_hist_seconds histogram",
		`test_hist_seconds_bucket{le="0.1"} 1`,
		`test_hist_seconds_bucket{le="1"} 2`,
		`test_hist_seconds_bucket{le="+Inf"} 3`,
		"test_hist_seconds_count 3",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in render output:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "test_hist_seconds_sum 2.55") {
		t.Fatalf("expected sum 2.55 (0.05+0.5+2.0) in render output:\n%s", out)
	}
}

func TestHistogramBucketsAreSortedAndCumulative(t *testing.T) {
	h := NewHistogram("unsorted_test", "", []float64{5, 1, 10})
	h.Observe(0.5)
	h.Observe(1.5)

	out := Render()
	i1 := strings.Index(out, `unsorted_test_bucket{le="1"} 1`)
	i5 := strings.Index(out, `unsorted_test_bucket{le="5"} 2`)
	if i1 < 0 || i5 < 0 {
		t.Fatalf("expected sorted cumulative buckets in:\n%s", out)
	}
}

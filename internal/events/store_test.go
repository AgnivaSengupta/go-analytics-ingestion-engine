package events

import (
	"context"
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 4, 11, 10, 0, 0, 0, time.UTC)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func row(session, visitor, name, path, source, ref string, at time.Duration) Row {
	return Row{SiteID: "s1", EventID: session + path + name + at.String(), Name: name, Host: "blog.io",
		Path: path, Source: source, RefHost: ref, Country: "India", Device: "desktop", Browser: "Firefox",
		Visitor: visitor, Session: session, Props: "{}", TS: t0.Add(at)}
}

// The fixture the old engine got wrong: a multi-page session split across
// writes, a bounce, and a session with a known duration.
func TestOverviewIsExactAcrossWrites(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	first := []Row{
		row("A", "v1", "pageview", "/", "google", "google.com", 0), // bounce, 0s
		row("B", "v2", "pageview", "/", "direct", "", 0),
		row("B", "v2", "pageview", "/a", "blog.io", "blog.io", time.Minute),
	}
	second := []Row{
		row("B", "v2", "pageview", "/b", "blog.io", "blog.io", 3*time.Minute), // B: 3 pages, 180s
		row("C", "v1", "pageview", "/pricing", "direct", "", time.Hour),       // C: 1 pageview + custom event, 30s
		row("C", "v1", "signup", "/pricing", "direct", "", time.Hour+30*time.Second),
		{SiteID: "other", EventID: "x", Name: "pageview", Visitor: "z", Session: "z", TS: t0}, // other site
	}
	for _, batch := range [][]Row{first, second} {
		if err := s.Write(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}

	ov, err := s.Overview(ctx, "s1", t0.Add(-time.Hour), t0.Add(2*time.Hour), "hour")
	if err != nil {
		t.Fatal(err)
	}
	got := ov.Totals
	if got.Pageviews != 5 || got.Visitors != 2 || got.Sessions != 3 {
		t.Fatalf("totals: %+v", got)
	}
	if math.Abs(got.BounceRate-2.0/3) > 1e-9 {
		t.Fatalf("bounce rate: want 2/3, got %v", got.BounceRate)
	}
	if math.Abs(got.AvgTimeSeconds-70) > 1e-9 { // (0 + 180 + 30) / 3
		t.Fatalf("avg time: want 70, got %v", got.AvgTimeSeconds)
	}
	if len(ov.Timeseries) != 2 || ov.Timeseries[0].Pageviews != 4 || ov.Timeseries[0].Sessions != 2 ||
		ov.Timeseries[1].Pageviews != 1 || !ov.Timeseries[1].BucketStart.Equal(t0.Add(time.Hour)) {
		t.Fatalf("timeseries: %+v", ov.Timeseries)
	}

	pages, err := s.Pages(ctx, "s1", t0.Add(-time.Hour), t0.Add(2*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if pages[0].PagePath != "/" || pages[0].Pageviews != 2 || pages[0].EntryCount != 2 ||
		pages[0].AvgTimeSeconds != 60 || pages[0].PageURL != "https://blog.io/" {
		t.Fatalf("top page: %+v", pages[0])
	}

	// Internal navigation (ref blog.io) must not become a source.
	src, err := s.Sources(ctx, "s1", t0.Add(-time.Hour), t0.Add(2*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(src) != 2 || src[0].Source != "direct" || src[0].Sessions != 2 || src[1].Source != "google" {
		t.Fatalf("sources: %+v", src)
	}

	countries, _ := s.Countries(ctx, "s1", t0.Add(-time.Hour), t0.Add(2*time.Hour), 10)
	if len(countries) != 1 || countries[0].Sessions != 3 {
		t.Fatalf("countries: %+v", countries)
	}
	if _, err := s.Devices(ctx, "s1", t0, t0, "id; DROP TABLE events", 10); err == nil {
		t.Fatal("devices must reject unknown breakdowns")
	}

	rt, err := s.Realtime(ctx, "s1", t0.Add(time.Hour+time.Minute))
	if err != nil || rt.ActiveVisitors != 1 || rt.Events != 2 || rt.TopPages[0].Name != "/pricing" {
		t.Fatalf("realtime: %+v %v", rt, err)
	}
}

func TestWriteIsAllOrNothing(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	good := []Row{row("A", "v", "pageview", "/", "", "", 0), row("A", "v", "pageview", "/x", "", "", time.Second)}
	bad := append(append([]Row{}, good...), row("A", "v", "pageview", "/\xff\xfe", "", "", 2*time.Second))

	if err := s.Write(ctx, bad); err == nil {
		t.Fatal("expected invalid UTF-8 to fail the batch")
	}
	if n, _ := s.Count(ctx, "s1"); n != 0 {
		t.Fatalf("failed batch must store nothing, got %d rows", n)
	}
	if err := s.Write(ctx, good); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Count(ctx, "s1"); n != 2 {
		t.Fatalf("retry must store exactly the batch, got %d", n)
	}

	if n, err := s.DeleteBefore(ctx, t0.Add(500*time.Millisecond)); err != nil || n != 1 {
		t.Fatalf("retention delete: %d %v", n, err)
	}
}

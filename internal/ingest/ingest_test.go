package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/events"
	"github.com/gofiber/fiber/v2"
)

const chromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

func app(ring *Ring[events.Row]) *fiber.App {
	keys := NewKeyCache(func(_ context.Context, k string) (string, error) {
		if k == "good" {
			return "site1", nil
		}
		return "", nil
	}, time.Minute)
	a := fiber.New()
	a.Post("/v1/ingest", Handler(ring, keys, nil))
	return a
}

func event(site, path string) string {
	return fmt.Sprintf(`{"site_id":%q,"visitor_id":"v","session_id":"s","event_name":"page_view","event_type":"page",
		"occurred_at":"2026-04-11T10:00:00Z","page_url":"https://blog.io%s","page_path":%q}`, site, path, path)
}

func post(t *testing.T, a *fiber.App, key, ua string, evs ...string) (int, string) {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/ingest", strings.NewReader(`{"events":[`+strings.Join(evs, ",")+`]}`))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("User-Agent", ua)
	res, err := a.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func TestIngestHandler(t *testing.T) {
	ring := NewRing[events.Row](4, 100)
	a := app(ring)

	if code, _ := post(t, a, "bad", chromeUA, event("site1", "/")); code != 401 {
		t.Fatalf("bad key: want 401, got %d", code)
	}
	if code, _ := post(t, a, "good", chromeUA, event("other", "/")); code != 403 {
		t.Fatalf("site mismatch: want 403, got %d", code)
	}
	code, body := post(t, a, "good", chromeUA, event("site1", "/"), event("", "/a"), event("site1", "no-slash"))
	if code != 202 || !strings.Contains(body, `"accepted_events":2`) || !strings.Contains(body, `"rejected_events":1`) {
		t.Fatalf("partial accept: %d %s", code, body)
	}
	if code, _ := post(t, a, "good", "Googlebot/2.1 (+http://www.google.com/bot.html)", event("site1", "/")); code != 202 || ring.Len() != 2 {
		t.Fatalf("bots are acknowledged but not stored: %d len=%d", code, ring.Len())
	}

	// Ring has 2 free slots: a 3-event request is rejected whole.
	if code, _ := post(t, a, "good", chromeUA, event("site1", "/1"), event("site1", "/2"), event("site1", "/3")); code != 503 {
		t.Fatalf("full buffer: want 503, got %d", code)
	}
	if ring.Len() != 2 {
		t.Fatalf("rejected request must not be half-stored, len=%d", ring.Len())
	}

	dst := make([]events.Row, 4)
	ring.Drain(dst)
	if r := dst[0]; r.Name != "pageview" || r.SiteID != "site1" || r.Browser != "Chrome" || r.Source != "direct" || r.EventID == "" {
		t.Fatalf("row fields: %+v", r)
	}
}

type fakeStore struct {
	mu       sync.Mutex
	failures int
	rows     []events.Row
}

func (f *fakeStore) Write(_ context.Context, rows []events.Row) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures > 0 {
		f.failures--
		return errors.New("disk on fire")
	}
	f.rows = append(f.rows, rows...)
	return nil
}

func (f *fakeStore) DeleteBefore(context.Context, time.Time) (int64, error) { return 0, nil }

func (f *fakeStore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rows)
}

func TestFlusherRetriesAndDrainsOnShutdown(t *testing.T) {
	ring := NewRing[events.Row](1024, 10)
	store := &fakeStore{failures: 2}
	fl := &Flusher{Ring: ring, Store: store, BatchSize: 10, Interval: 20 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { fl.Run(ctx); close(done) }()

	batch := make([]events.Row, 5)
	for i := 0; i < 20; i++ { // 100 rows
		for j := range batch {
			batch[j].EventID = fmt.Sprint(i*5 + j)
		}
		if !ring.PushBatch(batch) {
			t.Fatal("ring unexpectedly full")
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for store.count() < 60 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	for i := 0; i < 10; i++ { // more rows arrive right before shutdown
		ring.PushBatch(batch[:1])
	}
	cancel()
	<-done

	if store.count() != 110 {
		t.Fatalf("want all 110 rows written exactly once after 2 failures, got %d", store.count())
	}
	seen := map[string]int{}
	for _, r := range store.rows[:100] {
		seen[r.EventID]++
	}
	if len(seen) != 100 {
		t.Fatalf("duplicates or gaps: %d distinct ids", len(seen))
	}
}

package storage

import (
	"testing"
	"time"
)

func testCache(now time.Time) *sessionCache {
	c := newSessionCache(3, 2*time.Second)
	c.now = func() time.Time { return now }
	return c
}

func d(site, session string, count int, ts int64) *sessionDelta {
	return &sessionDelta{site: site, session: session, visitor: "v-" + session,
		count: count, minTS: ts, maxTS: ts, entry: "/in", exit: "/out"}
}

func TestLRUNewSessionsFlushImmediately(t *testing.T) {
	c := testCache(time.Now())
	batch := map[string]*sessionDelta{"s|a": d("s", "a", 1, 1)}
	flushes := c.plan(batch)
	if len(flushes) != 1 || flushes[0].session != "a" || flushes[0].count != 1 {
		t.Fatalf("new session must flush now: %+v", flushes)
	}
}

func TestLRUWithinTTLCoalesces(t *testing.T) {
	now := time.Now()
	c := testCache(now)
	c.plan(map[string]*sessionDelta{"s|a": d("s", "a", 1, 1)})

	// Same session, one second later (TTL 2s): no flush, delta accumulates.
	now = now.Add(time.Second)
	c.now = func() time.Time { return now }
	flushes := c.plan(map[string]*sessionDelta{"s|a": d("s", "a", 1, 2)})
	if len(flushes) != 0 {
		t.Fatalf("session within TTL must coalesce, got flushes %+v", flushes)
	}

	// flushAll drains the accumulated unflushed delta.
	all := c.flushAll()
	if len(all) != 1 || all[0].count != 1 || all[0].minTS != 2 || all[0].maxTS != 2 {
		t.Fatalf("accumulated delta = %+v, want count 1 spanning ts 2..2", all)
	}
}

func TestLRUTTLExpiryFlushesAccumulated(t *testing.T) {
	now := time.Now()
	c := testCache(now)
	c.plan(map[string]*sessionDelta{"s|a": d("s", "a", 1, 1)})

	// Coalesce an event within TTL
	now = now.Add(time.Second)
	c.now = func() time.Time { return now }
	c.plan(map[string]*sessionDelta{"s|a": d("s", "a", 1, 2)})

	// Next event after TTL expires
	now = now.Add(3 * time.Second) // past TTL from last flush
	c.now = func() time.Time { return now }
	flushes := c.plan(map[string]*sessionDelta{"s|a": d("s", "a", 1, 5)})
	if len(flushes) != 1 {
		t.Fatalf("expired session must flush, got %+v", flushes)
	}
	if flushes[0].count != 2 || flushes[0].minTS != 2 || flushes[0].maxTS != 5 {
		t.Fatalf("flush must carry accumulated delta: %+v", flushes[0])
	}
	// Entry reset: nothing pending anymore.
	if all := c.flushAll(); len(all) != 0 {
		t.Fatalf("post-flush cache must be clean, got %+v", all)
	}
}

func TestLRUEvictionFlushesPendingDelta(t *testing.T) {
	now := time.Now()
	c := testCache(now) // capacity 3
	c.plan(map[string]*sessionDelta{"s|a": d("s", "a", 1, 1)})

	now = now.Add(time.Second)
	c.now = func() time.Time { return now }
	// "a" coalesces into a pending delta...
	c.plan(map[string]*sessionDelta{"s|a": d("s", "a", 1, 2)})

	// ...then three NEW sessions evict LRU-order: "a" is oldest touched and
	// carries a pending delta of 1, so it must flush during eviction.
	now = now.Add(10 * time.Millisecond)
	c.now = func() time.Time { return now }
	flushes := c.plan(map[string]*sessionDelta{
		"s|b": d("s", "b", 1, 3), "s|c": d("s", "c", 1, 4), "s|e": d("s", "e", 1, 5),
	})

	var aFlush *sessionDelta
	for i := range flushes {
		if flushes[i].session == "a" {
			aFlush = &flushes[i]
		}
	}
	if aFlush == nil {
		t.Fatalf("evicted session with pending delta must flush, got %+v", flushes)
	}
	if aFlush.count != 1 || aFlush.minTS != 2 || aFlush.maxTS != 2 {
		t.Fatalf("eviction flush must carry the pending delta: %+v", aFlush)
	}
	if c.len() != 3 {
		t.Fatalf("cache must respect capacity, len=%d", c.len())
	}
}

func TestBatchSessionsAggregates(t *testing.T) {
	batch := batchSessions([]Event{
		{SiteID: "s", Session: "x", Visitor: "v", Path: "/1", OccurredAt: 10},
		{SiteID: "s", Session: "x", Visitor: "v", Path: "/2", OccurredAt: 20},
		{SiteID: "s", Session: "y", Visitor: "v", Path: "/3", OccurredAt: 15},
	})
	if len(batch) != 2 {
		t.Fatalf("want 2 sessions, got %d", len(batch))
	}
	x := batch["s|x"]
	if x.count != 2 || x.entry != "/1" || x.exit != "/2" || x.minTS != 10 || x.maxTS != 20 {
		t.Fatalf("session x = %+v", x)
	}
}

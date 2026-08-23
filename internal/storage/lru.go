package storage

import (
	"container/list"
	"time"
)

// Session LRU (plan 3.8). The sync writer coalesces per-session upserts:
// a session already flushed within flushTTL has its new events accumulated
// in the cache instead of hitting the hot row again; the accumulated delta
// flushes on the next batch after the TTL, on eviction, or on close.
// Correctness under crash-loss is guaranteed by FinalizeSessions, which
// recomputes session state from the events_v2 facts.

const (
	defaultSessionCacheSize = 10_000
	defaultSessionFlushTTL  = 2 * time.Second
)

type sessionDelta struct {
	site, session, visitor string
	count                  int
	minTS, maxTS           int64
	entry, exit            string
}

type sessionEntry struct {
	key       string
	delta     sessionDelta // accumulated un-flushed events (count may be 0)
	lastFlush time.Time
	lastTouch time.Time
	element   *list.Element
}

// sessionCache is an LRU of recent session writes. Not safe for concurrent
// use; the writer serializes batches (and each writer instance is
// single-threaded by construction).
type sessionCache struct {
	max       int
	flushTTL  time.Duration
	now       func() time.Time
	entries   map[string]*sessionEntry
	order     *list.List // front = most recently touched
	evictions []sessionDelta
}

func newSessionCache(max int, ttl time.Duration) *sessionCache {
	if max <= 0 {
		max = defaultSessionCacheSize
	}
	if ttl <= 0 {
		ttl = defaultSessionFlushTTL
	}
	return &sessionCache{
		max:      max,
		flushTTL: ttl,
		now:      time.Now,
		entries:  make(map[string]*sessionEntry),
		order:    list.New(),
	}
}

func (c *sessionCache) len() int { return len(c.entries) }

func (c *sessionCache) touch(e *sessionEntry) {
	e.lastTouch = c.now()
	c.order.MoveToFront(e.element)
}

// plan decides, for one batch's per-session aggregates, which sessions get
// DB upserts now and which are coalesced into the cache. Returned upserts
// are sorted by session key (deterministic lock ordering), and include
// accumulated deltas from TTL-expired or evicted entries.
func (c *sessionCache) plan(batch map[string]*sessionDelta) []sessionDelta {
	now := c.now()
	c.evictions = c.evictions[:0]

	var flushes []sessionDelta

	// Deterministic order.
	keys := make([]string, 0, len(batch))
	for k := range batch {
		keys = append(keys, k)
	}
	sortStrings(keys)

	for _, k := range keys {
		bd := batch[k]
		if e, ok := c.entries[k]; ok {
			c.touch(e)
			if now.Sub(e.lastFlush) < c.flushTTL {
				// Coalesce: accumulate the delta, no DB write.
				mergeDeltaInto(&e.delta, bd)
				continue
			}
			// TTL expired: flush accumulated + new delta together.
			merged := e.delta
			mergeDeltaInto(&merged, bd)
			flushes = append(flushes, merged)
			e.delta = sessionDelta{}
			e.lastFlush = now
			continue
		}

		// New session: flush immediately and cache it.
		flushes = append(flushes, *bd)
		c.put(&sessionEntry{
			key:       k,
			delta:     sessionDelta{},
			lastFlush: now,
			lastTouch: now,
		})

		// Evict LRU overflow; evicted entries with pending deltas must
		// flush now or their counts would be lost until finalization.
		for len(c.entries) > c.max {
			oldest := c.order.Back().Value.(*sessionEntry)
			c.remove(oldest)
			if oldest.delta.count > 0 {
				flushes = append(flushes, oldest.delta)
			}
		}
	}

	// Eviction flushes must also be key-ordered for lock ordering.
	if len(flushes) > 1 {
		sortSessionDeltas(flushes)
	}
	return flushes
}

func (c *sessionCache) put(e *sessionEntry) {
	e.element = c.order.PushFront(e)
	c.entries[e.key] = e
}

func (c *sessionCache) remove(e *sessionEntry) {
	c.order.Remove(e.element)
	delete(c.entries, e.key)
}

// flushAll drains every pending delta (writer close).
func (c *sessionCache) flushAll() []sessionDelta {
	var out []sessionDelta
	for _, e := range c.entries {
		if e.delta.count > 0 {
			out = append(out, e.delta)
		}
	}
	sortSessionDeltas(out)
	return out
}

func mergeDeltaInto(dst *sessionDelta, src *sessionDelta) {
	if dst.count == 0 {
		*dst = *src
		return
	}
	dst.count += src.count
	if src.minTS < dst.minTS {
		dst.minTS = src.minTS
		dst.entry = src.entry
	}
	if src.maxTS >= dst.maxTS {
		dst.maxTS = src.maxTS
		dst.exit = src.exit
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func sortSessionDeltas(d []sessionDelta) {
	for i := 1; i < len(d); i++ {
		for j := i; j > 0 && d[j].site+"|"+d[j].session < d[j-1].site+"|"+d[j-1].session; j-- {
			d[j], d[j-1] = d[j-1], d[j]
		}
	}
}

// batchSessions aggregates admitted events per (site, session) — the input
// to the cache plan.
func batchSessions(admitted []Event) map[string]*sessionDelta {
	batch := map[string]*sessionDelta{}
	for _, e := range admitted {
		k := e.SiteID + "|" + e.Session
		d, ok := batch[k]
		if !ok {
			batch[k] = &sessionDelta{site: e.SiteID, session: e.Session, visitor: e.Visitor,
				count: 1, minTS: e.OccurredAt, maxTS: e.OccurredAt, entry: e.Path, exit: e.Path}
			continue
		}
		mergeDeltaInto(d, &sessionDelta{site: e.SiteID, session: e.Session, visitor: e.Visitor,
			count: 1, minTS: e.OccurredAt, maxTS: e.OccurredAt, entry: e.Path, exit: e.Path})
	}
	return batch
}

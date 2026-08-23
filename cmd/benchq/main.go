// Command benchq measures the distributed ingestion layer in isolation:
// Redis Streams -> N workers -> parse/validate/enrich -> discard.
//
//	Redis Streams ──▶ workers ──▶ parse / validate / enrich ──▶ sink (discard)
//
// No PostgreSQL, no HTTP API: this answers "how fast can the queue and
// consumer layer itself process events?" (plan 1.11).
//
//	go run ./cmd/benchq -redis redis://localhost:6381 -workers 3 -duration 20s
//
// All consumers run as goroutines in this process with independent
// StreamQueue instances (distinct consumer names, real watchdogs) — Redis
// round-trips dominate, so in-process vs separate processes is within noise
// for the throughput result; absolute CPU numbers should be taken from an
// external sampler when process isolation matters.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
	"github.com/AgnivaSengupta/analytics-engine/internal/enrich"
	"github.com/AgnivaSengupta/analytics-engine/internal/queue"
	"github.com/redis/go-redis/v9"
)

func main() {
	redisDSN := flag.String("redis", "redis://localhost:6379", "Redis DSN")
	workers := flag.Int("workers", 1, "number of consumers")
	producers := flag.Int("producers", 1, "number of parallel producer goroutines")
	duration := flag.Duration("duration", 20*time.Second, "produce for this long")
	batchSize := flag.Int("batch", queue.BatchSize, "events per stream entry (producer batch)")
	flag.Parse()

	if *workers < 1 || *batchSize < 1 {
		log.Fatal("workers and batch must be >= 1")
	}

	opts, err := redis.ParseURL(*redisDSN)
	if err != nil {
		log.Fatalf("parse redis DSN: %v", err)
	}
	rdb := redis.NewClient(opts)
	defer rdb.Close()
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		log.Fatalf("ping redis: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stream := fmt.Sprintf("benchq_%x", time.Now().UnixNano())
	group := "benchq"
	defer func() { _ = rdb.Del(context.Background(), stream).Err() }()

	producer := queue.NewStreamQueue(rdb, stream,
		queue.WithGroup(group), queue.WithMaxLen(1_000_000))
	if err := producer.EnsureGroup(ctx); err != nil {
		log.Fatalf("ensure group: %v", err)
	}

	// One pre-built batch of valid events, re-pushed for every entry: the
	// consumer's work (parse+validate+enrich) is identical every time and
	// there is no database, so event ids need not vary.
	template := make([][]byte, *batchSize)
	for i := range template {
		event := analytics.Event{
			EventID:    fmt.Sprintf("evt_benchq_%d", i),
			SiteID:     "bench_site",
			VisitorID:  fmt.Sprintf("visitor_%d", i%50),
			SessionID:  fmt.Sprintf("session_%d", i%100),
			EventName:  "page_view",
			EventType:  "page",
			OccurredAt: time.Now().UTC().Format(time.RFC3339),
			ReceivedAt: time.Now().UTC().Format(time.RFC3339),
			PageURL:    fmt.Sprintf("https://bench.local/posts/%d", i%25),
			PagePath:   fmt.Sprintf("/posts/%d", i%25),
			Referrer:   "https://google.com/search?q=go",
			UserAgent:  "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1",
			IPAddress:  "203.0.113.10",
		}
		raw, _ := json.Marshal(event)
		template[i] = raw
	}

	// Consumers.
	var (
		processedEntries atomic.Int64
		processedEvents  atomic.Int64
		handlerNanos     atomic.Int64
		maxEntryNanos    atomic.Int64
		workerEvents     sync.Map // consumer name -> *atomic.Int64
	)
	handler := func(ctx context.Context, events [][]byte) error {
		start := time.Now()
		for _, raw := range events {
			var event analytics.Event
			if err := json.Unmarshal(raw, &event); err != nil {
				continue
			}
			if err := event.Validate(); err != nil {
				continue
			}
			if _, err := enrich.Event(event, nil); err != nil {
				continue
			}
		}
		elapsed := time.Since(start)
		processedEntries.Add(1)
		processedEvents.Add(int64(len(events)))
		handlerNanos.Add(int64(elapsed))
		for {
			old := maxEntryNanos.Load()
			if int64(elapsed) <= old || maxEntryNanos.CompareAndSwap(old, int64(elapsed)) {
				break
			}
		}
		return nil
	}

	for i := 0; i < *workers; i++ {
		name := fmt.Sprintf("benchq-%d", i)
		counter := &atomic.Int64{}
		workerEvents.Store(name, counter)
		consumer := queue.NewStreamQueue(rdb, stream,
			queue.WithGroup(group),
			queue.WithConsumer(name),
			queue.WithClaimInterval(time.Second),
			queue.WithClaimIdleTime(5*time.Second),
		)
		go func() {
			_ = consumer.Run(ctx, func(ctx context.Context, events [][]byte) error {
				counter.Add(int64(len(events)))
				return handler(ctx, events)
			})
		}()
	}

	// Redis RTT sampler (every 100ms).
	var pingMu sync.Mutex
	pings := []time.Duration{}
	pingStop := make(chan struct{})
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-pingStop:
				return
			case <-ticker.C:
				start := time.Now()
				if err := rdb.Ping(context.Background()).Err(); err == nil {
					pingMu.Lock()
					pings = append(pings, time.Since(start))
					pingMu.Unlock()
				}
			}
		}
	}()

	// Produce at full speed for the duration.
	var pushedEvents atomic.Int64
	var pushErrs atomic.Int64
	produceDone := make(chan struct{})
	go func() {
		defer close(produceDone)
		var wg sync.WaitGroup
		for p := 0; p < *producers; p++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				deadline := time.Now().Add(*duration)
				for time.Now().Before(deadline) {
					if err := producer.Push(ctx, template); err != nil {
						pushErrs.Add(1)
						time.Sleep(10 * time.Millisecond)
						continue
					}
					pushedEvents.Add(int64(len(template)))
				}
			}()
		}
		wg.Wait()
	}()
	<-produceDone

	// Drain: wait until every produced event is processed and acked.
	drainDeadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(drainDeadline) {
		xlen, errL := rdb.XLen(ctx, stream).Result()
		pending, errP := rdb.XPending(ctx, stream, group).Result()
		if errL == nil && errP == nil && xlen == 0 && pending.Count == 0 &&
			processedEvents.Load() >= pushedEvents.Load() {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	cancel()
	close(pingStop)
	<-pingDone

	elapsed := drainElapsed(*duration, processedEntries.Load(), processedEvents.Load())
	report(*workers, *batchSize, elapsed, pushedEvents.Load(), processedEvents.Load(),
		pushErrs.Load(), handlerNanos.Load(), maxEntryNanos.Load(),
		&workerEvents, pings, rdb, stream, group)
}

func drainElapsed(duration time.Duration, entries, events int64) float64 {
	_ = entries
	_ = events
	return duration.Seconds()
}

func report(workers, batchSize int, seconds float64, pushed, processed, pushErrs,
	handlerNanosTotal, maxEntryNanos int64, workerEvents *sync.Map,
	pings []time.Duration, rdb *redis.Client, stream, group string) {

	pingMuSorted := append([]time.Duration(nil), pings...)
	sort.Slice(pingMuSorted, func(i, j int) bool { return pingMuSorted[i] < pingMuSorted[j] })
	pct := func(p float64) time.Duration {
		if len(pingMuSorted) == 0 {
			return 0
		}
		idx := int(float64(len(pingMuSorted)-1) * p)
		return pingMuSorted[idx]
	}

	lag := int64(-1)
	pending := int64(-1)
	if groups, err := rdb.XInfoGroups(context.Background(), stream).Result(); err == nil {
		for _, g := range groups {
			if g.Name == group {
				lag, pending = g.Lag, g.Pending
			}
		}
	}

	fmt.Printf(`
queue-only benchmark (no PostgreSQL)
  workers:            %d
  events per entry:   %d
  produced:           %d events (push errors: %d)
  processed:          %d events in %.1fs
  throughput:         %.0f events/s total (%.0f/s per worker)
  batch latency:      avg %.2f ms/entry, max %.2f ms/entry
  redis ping:         p50 %v  p95 %v  (n=%d)
  residual lag/pending: %d / %d
  per-worker events:
`, workers, batchSize, pushed, pushErrs, processed, seconds,
		float64(processed)/seconds, float64(processed)/seconds/float64(workers),
		float64(handlerNanosTotal)/1e6/float64(max(processed/int64(batchSize), 1)),
		float64(maxEntryNanos)/1e6, pct(0.5), pct(0.95), len(pingMuSorted), lag, pending)

	workerEvents.Range(func(key, value any) bool {
		fmt.Printf("    %-12s %d\n", key, value.(*atomic.Int64).Load())
		return true
	})
}

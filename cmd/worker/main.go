package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
	"github.com/AgnivaSengupta/analytics-engine/internal/config"
	"github.com/AgnivaSengupta/analytics-engine/internal/enrich"
	"github.com/AgnivaSengupta/analytics-engine/internal/metrics"
	"github.com/AgnivaSengupta/analytics-engine/internal/queue"
	"github.com/AgnivaSengupta/analytics-engine/internal/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oschwald/geoip2-golang"
	"github.com/redis/go-redis/v9"
)

const (
	queueName        = queue.DefaultQueueName
	batchSize        = 500
	batchTimeout     = 5 * time.Second
	processAttempts  = 3
	retryBaseBackoff = 200 * time.Millisecond
)

type queuedMessage struct {
	Raw []byte
}

type eventEnvelope struct {
	Event analytics.Event
	Raw   []byte
}

func main() {
	var flags config.Flags
	flag.StringVar(&flags.ConfigFile, "config", "", "path to KEY=VALUE config file")
	flag.StringVar(&flags.Mode, "mode", "", "embedded | distributed")
	flag.StringVar(&flags.Queue, "queue", "", "stream | list")
	flag.StringVar(&flags.DBDSN, "dsn", "", "Postgres DSN")
	flag.StringVar(&flags.RedisDSN, "redis", "", "Redis DSN")
	flag.StringVar(&flags.GeoIPPath, "geoip", "", "path to GeoLite2 mmdb")
	flag.StringVar(&flags.Writer, "writer", "", "v1 | v2 write path")
	metricsAddr := flag.String("metrics", ":9091", `Prometheus metrics endpoint; "off" disables`)
	flag.Parse()

	cfg, err := config.Load(flags)
	if err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}

	if err := queue.InitRedis(cfg.RedisDSN); err != nil {
		log.Fatalf("Failed to init Redis: %v", err)
	}

	dbPool, err := pgxpool.New(context.Background(), cfg.DBDSN)
	if err != nil {
		log.Fatalf("Unable to connect to database: %v", err)
	}
	defer dbPool.Close()

	geoDB, err := openGeoDB(cfg.GeoIPPath)
	if err != nil {
		log.Printf("GeoIP database unavailable: %v", err)
	} else {
		defer geoDB.Close()
		log.Printf("GeoIP database loaded")
	}

	serveWorkerMetrics(*metricsAddr, dbPool, cfg.Queue)

	if cfg.Queue == config.QueueStream {
		runStreamConsumer(dbPool, geoDB, cfg.Writer)
		return
	}

	log.Println("Worker started. Listening for events...")
	consumer := queue.NewListQueue(queue.Client, queueName)
	processQueue(dbPool, geoDB, consumer, cfg.Writer)
}

// serveWorkerMetrics exposes the Prometheus registry on addr ("" or "off"
// disables it) and samples queue/PostgreSQL gauges in the background.
func serveWorkerMetrics(addr string, db *pgxpool.Pool, transport string) {
	if addr == "" || addr == "off" {
		return
	}

	go sampleGauges(db, transport)

	http.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = io.WriteString(w, metrics.Render())
	})
	go func() {
		log.Printf("worker metrics listening on %s", addr)
		if err := http.ListenAndServe(addr, nil); err != nil {
			log.Printf("metrics server stopped: %v", err)
		}
	}()
}

// sampleGauges polls queue state (depth, lag, pending, oldest pending age)
// and Postgres state (pool usage, WAL rate) into gauge metrics every 5s.
func sampleGauges(db *pgxpool.Pool, transport string) {
	var lastWAL float64
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)

		if queue.Client != nil {
			if transport == config.QueueStream {
				if n, err := queue.Client.XLen(ctx, queue.DefaultStreamName).Result(); err == nil {
					metrics.QueueDepthEntries.Set(float64(n))
				}
				groups, err := queue.Client.XInfoGroups(ctx, queue.DefaultStreamName).Result()
				if err == nil {
					for _, g := range groups {
						if g.Name != queue.DefaultStreamGroup {
							continue
						}
						lag := g.Lag
						if lag < 0 {
							lag = 0
						}
						metrics.ConsumerLagEntries.Set(float64(lag))
						metrics.PendingMessages.Set(float64(g.Pending))
					}
				}
				if pending, err := queue.Client.XPendingExt(ctx, &redis.XPendingExtArgs{
					Stream: queue.DefaultStreamName,
					Group:  queue.DefaultStreamGroup,
					Start:  "0-0",
					End:    "+",
					Count:  1,
				}).Result(); err == nil && len(pending) > 0 {
					metrics.OldestPendingAgeSec.Set(pending[0].Idle.Seconds())
				}
			} else if n, err := queue.Client.LLen(ctx, queue.DefaultQueueName).Result(); err == nil {
				metrics.QueueDepthEntries.Set(float64(n))
			}
		}

		stat := db.Stat()
		metrics.PoolAcquiredConns.Set(float64(stat.AcquiredConns()))
		metrics.PoolTotalConns.Set(float64(stat.TotalConns()))

		var wal float64
		if err := db.QueryRow(ctx, `SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')`).Scan(&wal); err == nil {
			if lastWAL > 0 && wal > lastWAL {
				metrics.WALBytesTotal.Add(int64(wal - lastWAL))
			}
			lastWAL = wal
		}

		cancel()
	}
}

// runStreamConsumer consumes the stream transport (QUEUE=stream). The
// commit-before-ack invariant: StreamQueue.Run acknowledges an entry only
// after processBatch reports every event durably stored or dead-lettered.
func runStreamConsumer(db *pgxpool.Pool, geoDB *geoip2.Reader, writerKind string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	stream := queue.NewStreamQueue(queue.Client, queue.DefaultStreamName,
		queue.WithDeadLetter(streamDeadLetter(db)),
	)

	var v2Writer *storage.PostgresWriter
	if writerKind == "v2" {
		v2Writer = storage.NewPostgresWriter(db)
	}

	handler := func(ctx context.Context, events [][]byte) error {
		metrics.RecordWorkerRead(len(events))
		if v2Writer != nil {
			return processBatchV2(ctx, db, v2Writer, events, geoDB)
		}
		batch := make([]queuedMessage, len(events))
		for i, raw := range events {
			batch[i] = queuedMessage{Raw: raw}
		}
		return processBatch(db, batch, geoDB)
	}

	log.Println("Worker started (stream mode). Listening for events...")
	if err := stream.Run(ctx, handler); err != nil {
		log.Fatalf("stream consumer stopped: %v", err)
	}
	log.Println("Shutting down worker...")
}

// processBatchV2 runs the V2 write path: parse/validate/enrich, map to the
// typed storage event, and hand the whole batch to the storage writer
// (COPY → gate → in-memory aggregate reduce → merge) in one transaction.
func processBatchV2(ctx context.Context, db *pgxpool.Pool, writer *storage.PostgresWriter, events [][]byte, geoDB *geoip2.Reader) error {
	mapped := make([]storage.Event, 0, len(events))
	siteIDs := make([]string, 0, len(events))
	eventIDs := make([]string, 0, len(events))
	for _, raw := range events {
		var event analytics.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			if dlqErr := persistDeadLetter(ctx, db, nil, raw, "parse_failed", "parse_failed: "+err.Error(), 1); dlqErr != nil {
				return dlqErr
			}
			continue
		}
		if err := event.Validate(); err != nil {
			if dlqErr := persistDeadLetter(ctx, db, &event, raw, "validation_failed", "validation_failed: "+err.Error(), 1); dlqErr != nil {
				return dlqErr
			}
			continue
		}
		enriched, err := enrichEvent(event, geoDB)
		if err != nil {
			if dlqErr := persistDeadLetter(ctx, db, &enriched, raw, "enrichment_failed", "enrichment_failed: "+err.Error(), 1); dlqErr != nil {
				return dlqErr
			}
			continue
		}
		mapped = append(mapped, mapToV2(enriched))
		siteIDs = append(siteIDs, enriched.SiteID)
		eventIDs = append(eventIDs, enriched.EventID)
	}
	if len(mapped) == 0 {
		return nil
	}
	if _, err := writer.WriteBatch(ctx, mapped); err != nil {
		return err
	}
	if len(siteIDs) > 0 {
		if tag, err := db.Exec(ctx, markReplayedSQL, siteIDs, eventIDs); err == nil {
			metrics.EventsReplayedTotal.Add(tag.RowsAffected())
		}
	}
	return nil
}

// mapToV2 projects an enriched pipeline event onto the typed V2 fact.
func mapToV2(e analytics.Event) storage.Event {
	occurred, _ := e.OccurredAtTime()
	received, _ := e.ReceivedAtTime()
	return storage.Event{
		SiteID:     e.SiteID,
		EventID:    e.EventID,
		Name:       eventName(e),
		Host:       enrich.Host(e.PageURL),
		Path:       e.PagePath,
		Title:      titleOf(e),
		RefHost:    enrich.Host(e.Referrer),
		Source:     ctxString(e.Context, "source"),
		Medium:     ctxString(e.Context, "medium"),
		Campaign:   ctxString(e.Context, "campaign"),
		Country:    ctxString(e.Context, "geo_country"),
		OS:         ctxString(e.Context, "os_name"),
		Browser:    browserOf(e),
		Device:     ctxString(e.Context, "device_type"),
		Visitor:    e.VisitorID,
		Session:    e.SessionID,
		OccurredAt: occurred.UnixMicro(),
		ReceivedAt: received.UnixMicro(),
	}
}

func eventName(e analytics.Event) string {
	if e.EventName == "page_view" || e.EventName == "pageview" {
		return "pageview"
	}
	return e.EventName
}

func titleOf(e analytics.Event) string {
	if v, ok := e.Properties["title"].(string); ok {
		return v
	}
	return ""
}

func browserOf(e analytics.Event) string {
	return ctxString(e.Context, "browser")
}

func ctxString(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// streamDeadLetter persists every event of an exhausted delivery to
// dead_letter_events, so the payload survives for replay (cmd/replay) before
// the entry is acknowledged. Per-event validation failures are dead-lettered
// inside processBatch; this sink covers batch-level failures whose attempt
// budget ran out.
func streamDeadLetter(db *pgxpool.Pool) queue.DeadLetterFunc {
	return func(ctx context.Context, entryID string, events [][]byte, attempts int64, err error) error {
		reason := fmt.Sprintf("delivery_exhausted after %d attempts: %v", attempts, err)
		code := queue.ErrorCode(err)
		var firstErr error
		for _, raw := range events {
			var parsed analytics.Event
			var event *analytics.Event
			if json.Unmarshal(raw, &parsed) == nil {
				event = &parsed
			}
			if dlqErr := persistDeadLetter(ctx, db, event, raw, code, reason, int(attempts)); dlqErr != nil && firstErr == nil {
				firstErr = dlqErr
			}
		}
		if firstErr == nil {
			metrics.DLQBatchesTotal.Inc()
		}
		return firstErr
	}
}

func openGeoDB(path string) (*geoip2.Reader, error) {
	return geoip2.Open(path)
}

func processQueue(db *pgxpool.Pool, geoDB *geoip2.Reader, consumer queue.Consumer, writerKind string) {
	var batch []queuedMessage
	ticker := time.NewTicker(batchTimeout)
	defer ticker.Stop()

	ctx := context.Background()
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	var v2Writer *storage.PostgresWriter
	if writerKind == "v2" {
		v2Writer = storage.NewPostgresWriter(db)
	}

	execBatch := func(b []queuedMessage) error {
		if len(b) == 0 {
			return nil
		}
		if v2Writer != nil {
			rawEvents := make([][]byte, len(b))
			for i, m := range b {
				rawEvents[i] = m.Raw
			}
			return processBatchV2(ctx, db, v2Writer, rawEvents, geoDB)
		}
		return processBatch(db, b, geoDB)
	}

	for {
		select {
		case <-sigChan:
			log.Println("Shutting down worker...")
			if len(batch) > 0 {
				_ = execBatch(batch)
			}
			return
		case <-ticker.C:
			if len(batch) > 0 {
				log.Printf("Timeout reached. Processing %d queued events.", len(batch))
				_ = execBatch(batch)
				batch = batch[:0]
			}
		default:
			message, err := dequeue(ctx, consumer)
			if err != nil {
				continue
			}

			metrics.RecordWorkerRead(1)
			batch = append(batch, message)

			if len(batch) >= batchSize {
				log.Printf("Batch full. Processing %d queued events.", len(batch))
				_ = execBatch(batch)
				batch = nil
			}
		}
	}
}

func dequeue(ctx context.Context, consumer queue.Consumer) (queuedMessage, error) {
	raw, err := consumer.Receive(ctx, time.Second)
	if err != nil {
		return queuedMessage{}, err
	}

	return queuedMessage{Raw: raw}, nil
}

// processBatch parses, validates, enriches, and transactionally writes a
// batch. It returns nil only when every event is durably handled — committed
// or dead-lettered — which is what allows the stream transport to ack. A
// non-nil return means the batch (or part of it) is NOT durably handled and
// must not be acknowledged.
func processBatch(db *pgxpool.Pool, batch []queuedMessage, geoDB *geoip2.Reader) error {
	batchStart := time.Now()
	computeStart := time.Now()
	ctx := context.Background()
	var readyToInsert []eventEnvelope
	deadLetterFailures := 0

	// 1. COMPUTE PHASE: Parse, Validate, and Enrich in Go memory
	for _, message := range batch {
		envelope, err := parseMessage(message)
		if err != nil {
			if dlqErr := persistDeadLetter(ctx, db, nil, message.Raw, "parse_failed", "parse_failed: "+err.Error(), 1); dlqErr != nil {
				log.Printf("failed to persist dead letter after parse error: %v", dlqErr)
				deadLetterFailures++
			}
			continue
		}

		if err := validateEvent(envelope.Event); err != nil {
			if dlqErr := persistDeadLetter(ctx, db, &envelope.Event, envelope.Raw, "validation_failed", "validation_failed: "+err.Error(), 1); dlqErr != nil {
				log.Printf("failed to persist dead letter after validation error: %v", dlqErr)
				deadLetterFailures++
			}
			continue
		}

		enriched, err := enrichEvent(envelope.Event, geoDB)
		if err != nil {
			if dlqErr := persistDeadLetter(ctx, db, &envelope.Event, envelope.Raw, "enrichment_failed", "enrichment_failed: "+err.Error(), 1); dlqErr != nil {
				log.Printf("failed to persist dead letter after enrichment error: %v", dlqErr)
				deadLetterFailures++
			}
			continue
		}

		envelope.Event = enriched
		readyToInsert = append(readyToInsert, envelope)
	}

	if len(readyToInsert) == 0 {
		if deadLetterFailures > 0 {
			return fmt.Errorf("%d dead-letter writes failed; batch not fully handled", deadLetterFailures)
		}
		return nil
	}

	// 2. + 3. I/O PHASE: one transactional write with retry. executeBatch
	// runs the idempotency gate first; only newly admitted events generate
	// derived writes, so retries and redeliveries are side-effect free.
	computeSeconds := time.Since(computeStart).Seconds()
	var lastErr error
	for attempt := 1; attempt <= processAttempts; attempt++ {
		admitted, err := executeBatch(ctx, db, readyToInsert)
		if err == nil {
			metrics.RecordBatchProcessed(admitted, computeSeconds, time.Since(batchStart).Seconds())
			log.Printf("Successfully processed batch: %d/%d events admitted", admitted, len(readyToInsert))
			if deadLetterFailures > 0 {
				// Committed, but some poison events could not be
				// dead-lettered; keep the delivery unacked so it is
				// redelivered rather than losing them.
				return fmt.Errorf("batch committed but %d dead-letter writes failed", deadLetterFailures)
			}
			return nil
		}

		lastErr = err
		if queue.IsDeadlock(err) {
			metrics.DeadlocksTotal.Inc()
		}
		if !isRetryable(err) || attempt == processAttempts {
			break
		}
		metrics.RetryTotal.Inc()
		log.Printf("Batch execution failed, retrying (%d/%d): %v", attempt, processAttempts, err)
		time.Sleep(time.Duration(attempt) * retryBaseBackoff)
	}

	metrics.DBErrorsTotal.Inc()
	log.Printf("❌ Failed to process batch of %d events after %d attempts. Error: %v", len(readyToInsert), processAttempts, lastErr)
	return fmt.Errorf("batch of %d events failed after %d attempts: %w", len(readyToInsert), processAttempts, lastErr)
}

// executeBatch writes a batch in one transaction with the idempotency gate
// as its first phase. See analytics.Event.IdempotencyKey for the contract.
//
// Phase 1 (gate): every event is offered to the canonical events table with
// ON CONFLICT (site_id, event_id) DO NOTHING. RowsAffected() reports which
// events were newly admitted and which were already durably stored — this
// is where (site_id, event_id) acts as THE idempotency boundary.
//
// Phase 2 (derive): only admitted events generate raw_events, visitors,
// sessions, and aggregate-work rows.
//
// Consequence: replaying a batch that previously committed (worker crashed
// after COMMIT before XACK, XAUTOCLAIM redelivery, retry after a lost
// connection) writes zero rows in every table. At-least-once delivery
// therefore produces exactly-once effects.
func executeBatch(ctx context.Context, db *pgxpool.Pool, envelopes []eventEnvelope) (int, error) {
	txStart := time.Now()
	statements := 0
	// Acquire a dedicated connection so a poisoned prepared-statement cache
	// can be destroyed (see fail below) without affecting the rest of the
	// pool.
	conn, err := db.Acquire(ctx)
	if err != nil {
		return 0, fmt.Errorf("acquire connection: %w", err)
	}

	hijacked := false
	defer func() {
		if !hijacked {
			conn.Release()
		}
	}()

	// fail wraps batch errors. On SQLSTATE 26000 (stale prepared statement —
	// the connection's statement cache no longer matches the server
	// session), it hijacks the connection from the pool and closes it hard:
	// the poisoned cache dies with the session, and the caller's retry runs
	// on a fresh connection. Retrying on the same connection can never
	// succeed, which is exactly the failure that silently dropped batches
	// in the v1 baseline.
	fail := func(err error, format string, args ...any) (int, error) {
		if queue.IsStaleStatement(err) {
			hijacked = true
			_ = conn.Hijack().Close(context.Background())
			log.Printf("stale statement cache detected (SQLSTATE 26000); connection rebuilt, batch will retry on a fresh session")
		}
		return 0, fmt.Errorf(format, append(args, err)...)
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return fail(err, "failed to begin tx: %w")
	}

	// Automatically rollback if something panics or errors out before commit
	defer func() { _ = tx.Rollback(ctx) }()

	type preparedEvent struct {
		env        eventEnvelope
		occurredAt time.Time
		receivedAt time.Time
		requestIP  any
		properties string
		context    string
	}

	events := make([]preparedEvent, len(envelopes))
	gate := &pgx.Batch{}
	for i, env := range envelopes {
		occurredAt, _ := env.Event.OccurredAtTime()
		receivedAt, _ := env.Event.ReceivedAtTime()

		var requestIP any
		if ip := parseIP(env.Event.IPAddress); ip != nil {
			requestIP = ip.String()
		}

		propertiesJSON, _ := json.Marshal(env.Event.Properties)
		contextJSON, _ := json.Marshal(env.Event.Context)
		events[i] = preparedEvent{
			env:        env,
			occurredAt: occurredAt,
			receivedAt: receivedAt,
			requestIP:  requestIP,
			properties: string(propertiesJSON),
			context:    string(contextJSON),
		}

		// IDEMPOTENCY GATE: admission by (site_id, event_id).
		gate.Queue(`
			INSERT INTO events (event_id, site_id, visitor_id, session_id, event_name, event_type, occurred_at, received_at, page_url, page_path, referrer, user_agent, ip_address, schema_version, properties, context)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15::jsonb, $16::jsonb)
			ON CONFLICT (site_id, event_id) DO NOTHING
		`, env.Event.EventID, env.Event.SiteID, env.Event.VisitorID, env.Event.SessionID, env.Event.EventName, env.Event.EventType, occurredAt, receivedAt, env.Event.PageURL, env.Event.PagePath, nullIfEmpty(env.Event.Referrer), nullIfEmpty(env.Event.UserAgent), requestIP, env.Event.SchemaVersion, string(propertiesJSON), string(contextJSON))
	}

	// Execute the gate and learn which events were newly admitted.
	br := tx.SendBatch(ctx, gate)
	admitted := make([]bool, len(events))
	admittedCount := 0
	for i := 0; i < gate.Len(); i++ {
		tag, err := br.Exec()
		if err != nil {
			br.Close() // Close immediately on error to free the connection
			return fail(err, "idempotency gate error at index %d: %w", i)
		}
		if tag.RowsAffected() == 1 {
			admitted[i] = true
			admittedCount++
		}
	}
	if err := br.Close(); err != nil {
		return fail(err, "error closing gate batch reader: %w")
	}
	statements += gate.Len()
	metrics.DuplicatesDetectedTotal.Add(int64(len(envelopes) - admittedCount))

	// Every gate-processed event is now provably durably handled — admitted
	// just now, or already committed earlier (RowsAffected 0). If any of
	// them sit in the dead-letter queue (e.g., replayed via cmd/replay),
	// this statement flips them to 'replayed' atomically with the commit,
	// which is how replay tooling learns its re-enqueue succeeded.
	siteIDs := make([]string, len(events))
	eventIDs := make([]string, len(events))
	for i, row := range events {
		siteIDs[i] = row.env.Event.SiteID
		eventIDs[i] = row.env.Event.EventID
	}

	// Pure replay (e.g., XAUTOCLAIM redelivery of a committed batch):
	// nothing was admitted, so nothing is derived. Mark any replayed DLQ
	// rows, commit, and report success — the delivery is durably handled
	// by definition.
	if admittedCount == 0 {
		mark := &pgx.Batch{}
		mark.Queue(markReplayedSQL, siteIDs, eventIDs)
		replayed, err := execStmts(ctx, tx, mark, "mark replayed")
		if err != nil {
			return fail(err, "%w")
		}
		if err := tx.Commit(ctx); err != nil {
			return fail(err, "failed to commit no-op tx: %w")
		}
		statements += mark.Len()
		metrics.EventsReplayedTotal.Add(replayed)
		metrics.RecordTransaction(time.Since(txStart).Seconds(), statements)
		return 0, nil
	}

	// Derive: raw payload, identity rollups, and aggregate work — only for
	// events the gate admitted.
	derive := &pgx.Batch{}
	for i, row := range events {
		if !admitted[i] {
			continue
		}
		event := row.env.Event

		// Raw Event (audit payload)
		derive.Queue(`
			INSERT INTO raw_events (site_id, event_id, received_at, payload, source_type, request_ip, user_agent)
			VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7)
		`, event.SiteID, event.EventID, row.receivedAt, string(row.env.Raw), detectSourceType(event), row.requestIP, nullIfEmpty(event.UserAgent))

		// Visitor Upsert
		derive.Queue(`
			INSERT INTO visitors (site_id, visitor_id, first_seen_at, last_seen_at, first_referrer, last_referrer, first_page_url, last_page_url)
			VALUES ($1, $2, $3, $3, $4, $4, $5, $5)
			ON CONFLICT (site_id, visitor_id) DO UPDATE SET
				last_seen_at = GREATEST(visitors.last_seen_at, EXCLUDED.last_seen_at),
				last_referrer = COALESCE(EXCLUDED.last_referrer, visitors.last_referrer),
				last_page_url = COALESCE(EXCLUDED.last_page_url, visitors.last_page_url),
				updated_at = NOW()
		`, event.SiteID, event.VisitorID, row.occurredAt, nullIfEmpty(event.Referrer), event.PageURL)

		// Session Upsert
		derive.Queue(`
			INSERT INTO sessions (site_id, session_id, visitor_id, started_at, ended_at, landing_page_url, landing_page_path, landing_referrer, device_type, os_name, geo_country, source, medium, campaign)
			VALUES ($1, $2, $3, $4, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (site_id, session_id) DO UPDATE SET
				ended_at = GREATEST(sessions.ended_at, EXCLUDED.ended_at),
				visitor_id = EXCLUDED.visitor_id,
				device_type = COALESCE(sessions.device_type, EXCLUDED.device_type),
				os_name = COALESCE(sessions.os_name, EXCLUDED.os_name),
				geo_country = COALESCE(sessions.geo_country, EXCLUDED.geo_country),
				source = COALESCE(sessions.source, EXCLUDED.source),
				medium = COALESCE(sessions.medium, EXCLUDED.medium),
				campaign = COALESCE(sessions.campaign, EXCLUDED.campaign),
				updated_at = NOW()
		`, event.SiteID, event.SessionID, event.VisitorID, row.occurredAt, event.PageURL, event.PagePath, nullIfEmpty(event.Referrer), contextString(event.Context, "device_type"), contextString(event.Context, "os_name"), contextString(event.Context, "geo_country"), contextString(event.Context, "source"), contextString(event.Context, "medium"), contextString(event.Context, "campaign"))

		// Aggregate Work
		derive.Queue(`
			INSERT INTO aggregate_work_queue (site_id, event_id, occurred_at, status)
			VALUES ($1, $2, $3, 'pending')
			ON CONFLICT (site_id, event_id) DO NOTHING
		`, event.SiteID, event.EventID, row.occurredAt)
	}

	// Mark any dead-lettered events in this batch as replayed (see above).
	derive.Queue(markReplayedSQL, siteIDs, eventIDs)

	dr := tx.SendBatch(ctx, derive)
	var replayed int64
	for i := 0; i < derive.Len(); i++ {
		tag, err := dr.Exec()
		if err != nil {
			dr.Close() // Close immediately on error to free the connection
			return fail(err, "derive error at index %d: %w", i)
		}
		if i == derive.Len()-1 {
			// The mark-replayed statement is queued last; its rows-affected
			// count is how many DLQ rows this commit resolved.
			replayed = tag.RowsAffected()
		}
	}
	if err := dr.Close(); err != nil {
		return fail(err, "error closing derive batch reader: %w")
	}

	if err := tx.Commit(ctx); err != nil {
		return fail(err, "failed to commit batch tx: %w")
	}

	statements += derive.Len()
	metrics.EventsReplayedTotal.Add(replayed)
	metrics.RecordTransaction(time.Since(txStart).Seconds(), statements)
	return admittedCount, nil
}

// markReplayedSQL flips dead-letter rows for events that just committed (or
// were already committed) to 'replayed', atomically with the batch that
// proves them durably handled.
const markReplayedSQL = `
	UPDATE dead_letter_events d
	SET status = 'replayed', replayed_at = NOW(), replay_status = 'replayed'
	FROM unnest($1::text[], $2::text[]) AS k(sid, eid)
	WHERE d.site_id = k.sid AND d.event_id = k.eid AND d.status <> 'replayed'
`

// execStmts runs and closes a small statement batch within tx, returning
// the rows affected by its last statement.
func execStmts(ctx context.Context, tx pgx.Tx, b *pgx.Batch, what string) (int64, error) {
	br := tx.SendBatch(ctx, b)
	var last int64
	for i := 0; i < b.Len(); i++ {
		tag, err := br.Exec()
		if err != nil {
			br.Close()
			return 0, fmt.Errorf("%s error at index %d: %w", what, i, err)
		}
		last = tag.RowsAffected()
	}
	return last, br.Close()
}

func parseMessage(message queuedMessage) (eventEnvelope, error) {
	var event analytics.Event
	if err := json.Unmarshal(message.Raw, &event); err != nil {
		return eventEnvelope{}, err
	}

	return eventEnvelope{
		Event: event,
		Raw:   message.Raw,
	}, nil
}

func validateEvent(event analytics.Event) error {
	return event.Validate()
}

// persistDeadLetter records a failed event. Identified events (site_id +
// event_id present) have exactly one row: repeat failures update the
// existing row's failure metadata and last_failed_at instead of inserting
// duplicates. Unparseable events carry no identity and append new rows.
func persistDeadLetter(ctx context.Context, db *pgxpool.Pool, event *analytics.Event, raw []byte, code, reason string, attempt int) error {
	var siteID any
	var eventID any
	if event != nil {
		siteID = nullIfEmpty(event.SiteID)
		eventID = nullIfEmpty(event.EventID)
	}

	_, err := db.Exec(ctx, `
		INSERT INTO dead_letter_events (
			site_id, event_id, payload, failure_reason, error_code,
			attempt_count, first_failed_at, last_failed_at, status
		)
		VALUES ($1, $2, $3::jsonb, $4, $5, $6, NOW(), NOW(), 'pending')
		ON CONFLICT (site_id, event_id) WHERE site_id IS NOT NULL AND event_id IS NOT NULL DO UPDATE SET
			failure_reason = EXCLUDED.failure_reason,
			error_code = EXCLUDED.error_code,
			attempt_count = GREATEST(dead_letter_events.attempt_count, EXCLUDED.attempt_count),
			last_failed_at = NOW(),
			status = 'pending',
			replay_status = CASE WHEN dead_letter_events.status = 'replayed'
				THEN 'failed' ELSE dead_letter_events.replay_status END
	`,
		siteID,
		eventID,
		serializeDeadLetterPayload(raw),
		reason,
		nullIfEmpty(code),
		attempt,
	)
	if err == nil {
		metrics.RecordDeadLetterEvents(1)
	}

	return err
}

// Enrichment lives in internal/enrich so benchmarks and embedded mode run
// the identical pipeline; these aliases keep the historical names.
func enrichEvent(event analytics.Event, geoDB *geoip2.Reader) (analytics.Event, error) {
	return enrich.Event(event, geoDB)
}

func deriveSource(referrer string) (string, string) { return enrich.Source(referrer) }

func extractUTM(pageURL, key string) string { return enrich.UTM(pageURL, key) }

func extractHost(value string) string { return enrich.Host(value) }

func deriveGeoCountry(ipAddress string, geoDB *geoip2.Reader) string {
	return enrich.GeoCountry(ipAddress, geoDB)
}

func parseIP(value string) net.IP { return enrich.IP(value) }

func detectSourceType(event analytics.Event) string {
	if strings.HasPrefix(strings.ToLower(event.EventType), "server") {
		return "server"
	}
	return "browser"
}

func contextString(ctxMap map[string]any, key string) any {
	if ctxMap == nil {
		return nil
	}
	value, ok := ctxMap[key]
	if !ok {
		return nil
	}

	str := strings.TrimSpace(toString(value))
	if str == "" {
		return nil
	}
	return str
}

func toString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	default:
		return fmt.Sprint(value)
	}
}

func serializeDeadLetterPayload(raw []byte) string {
	if json.Valid(raw) {
		return string(raw)
	}

	payload, err := json.Marshal(map[string]string{
		"raw_text": string(raw),
	})
	if err != nil {
		return `{"raw_text":"unavailable"}`
	}
	return string(payload)
}

func nullIfEmpty(value string) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

// isRetryable delegates to the shared error classifier: transient
// infrastructure failures (08xxx connection, 40xxx deadlock, 53xxx resource,
// 26000 stale statement cache, net/context errors) are retried. Notably
// 26000 IS retryable here — the connection rebuild in executeBatch makes
// the retry land on a fresh session — fixing the baseline's silent-loss
// failure chain where it was treated as fatal.
func isRetryable(err error) bool {
	return queue.IsTransient(err)
}

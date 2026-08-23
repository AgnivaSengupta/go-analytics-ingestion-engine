package metrics

// Worker, queue, PostgreSQL, and reliability metrics for the ingestion
// pipeline (plan 1.14). Each worker process exposes these in Prometheus
// text format on its metrics endpoint; an aggregator scrapes all workers
// plus the api to form the system view.

// --- Worker ---------------------------------------------------------------

var (
	EventsProcessedTotal = NewCounter("events_processed_total",
		"Events durably handled (committed or dead-lettered) by this worker.")
	BatchesProcessedTotal = NewCounter("batches_processed_total",
		"Batches handed to processBatch by this worker.")
	BatchDurationSeconds = NewHistogram("batch_duration_seconds",
		"Full processBatch wall time: compute phase plus transaction.", secondsBuckets)
	ProcessingDurationSeconds = NewHistogram("processing_duration_seconds",
		"Compute-phase time only: parse, validate, enrich.", secondsBuckets)
	RetryTotal = NewCounter("retry_total",
		"In-process batch execution retries (transient failures).")
)

// --- Dead letters ---------------------------------------------------------

var (
	DLQBatchesTotal = NewCounter("dlq_batches_total",
		"Stream entries dead-lettered after exhausting the attempt budget.")
	DLQEventsTotal = NewCounter("events_dlqed_total",
		"Events written to the dead-letter queue (per-event and batch-exhausted).")
)

// --- PostgreSQL -----------------------------------------------------------

var (
	TransactionDurationSeconds = NewHistogram("transaction_duration_seconds",
		"Worker batch transaction (BEGIN..COMMIT) duration.", secondsBuckets)
	SQLStatementsTotal = NewCounter("sql_statements_total",
		"SQL statements executed inside batch transactions.")
	DBErrorsTotal = NewCounter("db_errors_total",
		"Batch transactions that failed after all retries.")
	DeadlocksTotal = NewCounter("deadlocks_total",
		"PostgreSQL deadlocks (SQLSTATE 40P01) encountered.")
	WALBytesTotal = NewCounter("wal_bytes_total",
		"WAL bytes generated (sampled from pg_current_wal_lsn deltas).")
	PoolAcquiredConns = NewGauge("pool_acquired_conns",
		"Postgres pool connections currently acquired.")
	PoolTotalConns = NewGauge("pool_total_conns",
		"Postgres pool connections currently open.")
)

// --- Queue (sampled gauges) -----------------------------------------------

var (
	QueueDepthEntries = NewGauge("queue_depth",
		"Entries currently in the stream (producer batches, untrimmed).")
	ConsumerLagEntries = NewGauge("consumer_lag",
		"Entries not yet delivered to any consumer in the group.")
	PendingMessages = NewGauge("pending_messages",
		"Entries delivered but not yet acked (across all consumers).")
	OldestPendingAgeSec = NewGauge("oldest_pending_age_seconds",
		"Idle time of the oldest unacked entry.")
)

// --- Reliability ----------------------------------------------------------

var (
	RedeliveriesTotal = NewCounter("redeliveries_total",
		"Entries redelivered: own-pending drain restarts plus XAUTOCLAIM reclaims.")
	DuplicatesDetectedTotal = NewCounter("duplicates_detected_total",
		"Events rejected by the (site_id, event_id) idempotency gate as already stored.")
	EventsReplayedTotal = NewCounter("events_replayed_total",
		"Dead-lettered events marked replayed by a committing transaction.")
)

// Recorder helpers keep call sites terse and names in one place.

func RecordBatchProcessed(events int, computeSeconds, batchSeconds float64) {
	BatchesProcessedTotal.Inc()
	EventsProcessedTotal.Add(int64(events))
	ProcessingDurationSeconds.Observe(computeSeconds)
	BatchDurationSeconds.Observe(batchSeconds)
}

func RecordTransaction(seconds float64, statements int) {
	TransactionDurationSeconds.Observe(seconds)
	SQLStatementsTotal.Add(int64(statements))
}

func RecordDeadLetterEvents(events int) {
	DLQEventsTotal.Add(int64(events))
}

// Package storage is the V2 batch-oriented writer abstraction (plan 3.6).
// The worker is independent of the database implementation; Postgres ships
// first, SQLite (embedded mode) follows the same interface.
package storage

import "context"

// Event is a fully-enriched, typed V2 event — everything the fact table and
// the aggregate tier need, nothing they don't. Timestamps are unix micro.
type Event struct {
	SiteID     string
	EventID    string
	Name       string // "pageview" or custom event name
	Host       string
	Path       string
	Title      string
	RefHost    string
	Source     string
	Medium     string
	Campaign   string
	Country    string
	OS         string
	Browser    string
	Device     string
	Visitor    string
	Session    string
	Props      []byte // JSON, allowlisted upstream
	OccurredAt int64
	ReceivedAt int64
}

// IsPageview reports whether the event counts as a page view.
func (e Event) IsPageview() bool { return e.Name == "pageview" }

// Writer durably admits a batch of events and maintains every derived
// aggregate, atomically. It returns the number of events newly admitted;
// events rejected by the (site_id, event_id) idempotency gate are counted
// as zero and produce no side effects, so replaying a committed batch is a
// no-op. A non-nil error means the batch (or part of it) is not durably
// handled and must not be acknowledged.
type Writer interface {
	WriteBatch(ctx context.Context, events []Event) (admitted int, err error)
}

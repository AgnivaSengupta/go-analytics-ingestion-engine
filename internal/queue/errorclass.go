package queue

import (
	"context"
	"errors"
	"net"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// IsTransient reports whether err is a transient infrastructure failure that
// warrants retry, as opposed to a permanent failure that should dead-letter
// after the attempt budget is spent.
//
// Transient classes (retry; never dead-letter — the events themselves are
// valid, and an infrastructure outage must not dump a backlog into the DLQ):
//
//	08xxx  connection failure          (reconnect happens via the pool)
//	40xxx  transaction class, deadlock (40P01) — retry with backoff
//	53xxx  resource exhaustion         (disk full, too many connections)
//	26000  invalid statement name      — pgx's prepared-statement cache is
//	       stale for this connection (typically after a failed tx or a
//	       server-side reset). NEVER treat as fatal: rebuild the connection
//	       (see the worker's hijack path) and retry.
//
// Everything else (constraint violations, syntax, bad data at the SQL layer,
// unknown errors) is classified permanent: retry up to maxAttempts, then
// dead-letter.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case strings.HasPrefix(pgErr.Code, "08"),
			strings.HasPrefix(pgErr.Code, "40"),
			strings.HasPrefix(pgErr.Code, "53"),
			pgErr.Code == "26000":
			return true
		}
		return false
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}

	return false
}

// IsStaleStatement reports whether err is SQLSTATE 26000 — the connection's
// prepared-statement cache no longer matches the server session. The remedy
// is to destroy the connection (its cache dies with it) and retry on a fresh
// one; retrying on the same connection can never succeed.
func IsStaleStatement(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "26000"
}

// IsDeadlock reports whether err is SQLSTATE 40P01.
func IsDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

// ErrorCode extracts a machine-readable failure code for dead-letter
// records: the PostgreSQL SQLSTATE when present, else "unknown".
func ErrorCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return "unknown"
}

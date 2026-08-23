package query

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestLiveWindowStart(t *testing.T) {
	now := time.Date(2026, 4, 11, 14, 37, 45, 0, time.UTC)

	if got := liveWindowStart("day", now); !got.Equal(time.Date(2026, 4, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("day live window start mismatch: got %s", got)
	}

	if got := liveWindowStart("hour", now); !got.Equal(time.Date(2026, 4, 11, 14, 0, 0, 0, time.UTC)) {
		t.Fatalf("hour live window start mismatch: got %s", got)
	}
}

func TestAggregateWindowEnd(t *testing.T) {
	liveStart := time.Date(2026, 4, 11, 0, 0, 0, 0, time.UTC)

	if got := aggregateWindowEnd(time.Date(2026, 4, 10, 23, 0, 0, 0, time.UTC), liveStart); !got.Equal(time.Date(2026, 4, 10, 23, 0, 0, 0, time.UTC)) {
		t.Fatalf("historical window end mismatch: got %s", got)
	}

	if got := aggregateWindowEnd(time.Date(2026, 4, 11, 12, 0, 0, 0, time.UTC), liveStart); !got.Equal(liveStart) {
		t.Fatalf("current-period window end mismatch: got %s want %s", got, liveStart)
	}
}

func TestGetRealtimeReturnsStatsQueryError(t *testing.T) {
	wantErr := errors.New("stats query failed")
	db := fakeRealtimeQuerier{
		row: fakeRow{err: wantErr},
	}

	_, err := getRealtime(context.Background(), &db, "site_1", time.Date(2026, 4, 11, 14, 0, 0, 0, time.UTC))
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected stats query error, got %v", err)
	}
}

func TestGetRealtimeReturnsPagesQueryError(t *testing.T) {
	wantErr := errors.New("pages query failed")
	db := fakeRealtimeQuerier{
		row:        fakeRow{},
		queryErrAt: 1,
		queryErr:   wantErr,
	}

	_, err := getRealtime(context.Background(), &db, "site_1", time.Date(2026, 4, 11, 14, 0, 0, 0, time.UTC))
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected pages query error, got %v", err)
	}
}

type fakeRealtimeQuerier struct {
	row        fakeRow
	queryCalls int
	queryErrAt int
	queryErr   error
}

func (f *fakeRealtimeQuerier) QueryRow(context.Context, string, ...any) pgx.Row {
	return f.row
}

func (f *fakeRealtimeQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	f.queryCalls++
	if f.queryErrAt > 0 && f.queryCalls == f.queryErrAt {
		return nil, f.queryErr
	}
	return fakeRows{}, nil
}

type fakeRow struct {
	err error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}

	for _, d := range dest {
		switch v := d.(type) {
		case *int64:
			*v = 0
		}
	}
	return nil
}

type fakeRows struct{}

func (fakeRows) Close()                                       {}
func (fakeRows) Err() error                                   { return nil }
func (fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (fakeRows) Next() bool                                   { return false }
func (fakeRows) Scan(dest ...any) error                       { return nil }
func (fakeRows) Values() ([]any, error)                       { return nil, nil }
func (fakeRows) RawValues() [][]byte                          { return nil }
func (fakeRows) Conn() *pgx.Conn                              { return nil }

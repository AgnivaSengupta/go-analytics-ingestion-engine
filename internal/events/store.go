// Package events stores raw analytics events in DuckDB and answers stats
// queries straight from them. There are no rollup tables: every number is
// computed from the events at query time, so it can't drift.
package events

import (
	"context"
	"database/sql"
	"database/sql/driver"
	_ "embed"
	"fmt"
	"strings"
	"sync"
	"time"

	duckdb "github.com/duckdb/duckdb-go/v2"
)

//go:embed schema.sql
var schema string

// Row is one stored event. All fields are values, so the ingest ring buffer
// can hold Rows without per-event allocation.
type Row struct {
	SiteID, EventID, Name    string
	Host, Path, Title        string
	RefHost                  string
	Source, Medium, Campaign string
	Country                  string
	OS, Browser, Device      string
	Visitor, Session         string
	Props                    string // JSON object
	TS                       time.Time
}

// Store wraps one DuckDB database. Reads go through db's connection pool;
// all writes go through the single writer connection under wmu, which keeps
// DuckDB's one-writer rule inside this process.
type Store struct {
	db  *sql.DB
	wmu sync.Mutex
	w   *sql.Conn
}

// Open opens (creating if needed) the DuckDB file at path; "" is in-memory.
func Open(path string) (*Store, error) {
	connector, err := duckdb.NewConnector(path, nil)
	if err != nil {
		return nil, fmt.Errorf("open duckdb: %w", err)
	}
	db := sql.OpenDB(connector)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply events schema: %w", err)
	}
	w, err := db.Conn(context.Background())
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, w: w}, nil
}

// Close checkpoints the WAL into the main file and closes the database.
func (s *Store) Close() error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, _ = s.w.ExecContext(context.Background(), `CHECKPOINT`)
	s.w.Close()
	return s.db.Close()
}

// Write appends rows in a single transaction: either every row is stored
// or none is, so retrying a failed batch never duplicates events.
func (s *Store) Write(ctx context.Context, rows []Row) error {
	if len(rows) == 0 {
		return nil
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()

	if _, err := s.w.ExecContext(ctx, `BEGIN TRANSACTION`); err != nil {
		return err
	}
	err := s.w.Raw(func(dc any) error {
		app, err := duckdb.NewAppenderFromConn(dc.(driver.Conn), "", "events")
		if err != nil {
			return err
		}
		for i := range rows {
			r := &rows[i]
			if err := app.AppendRow(r.SiteID, r.EventID, r.TS, r.Name, r.Host, r.Path, r.Title,
				r.RefHost, r.Source, r.Medium, r.Campaign, r.Country, r.OS, r.Browser, r.Device,
				r.Visitor, r.Session, r.Props); err != nil {
				app.Close()
				return err
			}
		}
		return app.Close() // flushes into the open transaction
	})
	if err != nil {
		_, _ = s.w.ExecContext(context.Background(), `ROLLBACK`)
		return fmt.Errorf("append %d events: %w", len(rows), err)
	}
	if _, err := s.w.ExecContext(ctx, `COMMIT`); err != nil {
		_, _ = s.w.ExecContext(context.Background(), `ROLLBACK`)
		return fmt.Errorf("commit %d events: %w", len(rows), err)
	}
	return nil
}

// DeleteBefore removes events older than cutoff (retention).
func (s *Store) DeleteBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	res, err := s.w.ExecContext(ctx, `DELETE FROM events WHERE ts < ?`, cutoff.UTC())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Backup exports the whole database as Parquet files into dir.
func (s *Store) Backup(ctx context.Context, dir string) error {
	_, err := s.db.ExecContext(ctx, `EXPORT DATABASE '`+strings.ReplaceAll(dir, "'", "''")+`' (FORMAT parquet)`)
	return err
}

// Count returns the number of stored events for a site (tests and health).
func (s *Store) Count(ctx context.Context, siteID string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE site_id = ?`, siteID).Scan(&n)
	return n, err
}

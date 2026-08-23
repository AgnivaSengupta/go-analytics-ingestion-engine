package queue

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func pgErr(code, message string) error {
	return &pgconn.PgError{Code: code, Message: message}
}

func TestIsTransient(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil is not transient", nil, false},
		{"deadlock 40P01", pgErr("40P01", "deadlock detected"), true},
		{"serialization failure 40001", pgErr("40001", "could not serialize"), true},
		{"connection failure 08006", pgErr("08006", "connection terminated"), true},
		{"connection exception 08P01", pgErr("08P01", "protocol violation"), true},
		{"disk full 53100", pgErr("53100", "disk full"), true},
		{"too many connections 53300", pgErr("53300", "too many connections"), true},
		{"stale prepared statement 26000", pgErr("26000", `prepared statement "stmtcache_x" does not exist`), true},
		{"unique violation 23505 is permanent", pgErr("23505", "duplicate key"), false},
		{"syntax error 42601 is permanent", pgErr("42601", "syntax error"), false},
		{"invalid password 28P01 is permanent", pgErr("28P01", "password authentication failed"), false},
		{"other 26xxx 26001 is permanent", pgErr("26001", "invalid password"), false},
		{"wrapped deadlock", fmt.Errorf("batch failed: %w", pgErr("40P01", "deadlock detected")), true},
		{"context canceled", context.Canceled, true},
		{"context deadline", context.DeadlineExceeded, true},
		{"plain error is permanent", errors.New("something broke"), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTransient(tc.err); got != tc.want {
				t.Fatalf("IsTransient(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestIsTransientNetErrors(t *testing.T) {
	var timeout net.Error = &net.DNSError{IsTimeout: true}
	if !IsTransient(timeout) {
		t.Fatal("net timeout errors must be transient")
	}
	if !IsTransient(fmt.Errorf("dial: %w", timeout)) {
		t.Fatal("wrapped net errors must be transient")
	}
}

func TestIsStaleStatement(t *testing.T) {
	if !IsStaleStatement(pgErr("26000", "invalid statement name")) {
		t.Fatal("26000 must be a stale statement")
	}
	if IsStaleStatement(pgErr("08006", "connection terminated")) {
		t.Fatal("only 26000 is a stale statement")
	}
	if !IsStaleStatement(fmt.Errorf("wrapped: %w", pgErr("26000", "x"))) {
		t.Fatal("wrapping must be unwrapped: wrapped 26000 is a stale statement")
	}
	if IsStaleStatement(nil) {
		t.Fatal("nil is not stale")
	}
}

package queue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
)

// fakeStreamClient records XAdd calls and replays scripted per-call results
// (nil once the script is exhausted), standing in for the Redis transport.
// The consumer side serves scripted read rounds in order and records acks.
type fakeStreamClient struct {
	mu     sync.Mutex
	adds   []*redis.XAddArgs
	script []error

	groupCreates []groupCreateCall
	groupErr     error

	// reads: scripted XREADGROUP results for new (">") reads, popped in
	// order; an error result ends the script and further reads return Nil.
	reads      [][]redis.XStream
	pending    []redis.XMessage // served to ID reads ("0")
	readErrors []error

	// claimRounds: scripted XAUTOCLAIM results, popped in order; once
	// exhausted, sweeps return an empty scan.
	claimRounds []claimRound
	claims      []redis.XAutoClaimArgs

	// pendingCounts: scripted PEL delivery counters by entry ID (Redis's
	// XPENDING RetryCount); missing entries read as empty.
	pendingCounts map[string]int64
	pendingErr    error

	// deadLetters records sink invocations when a DeadLetterFunc is wired
	// via WithDeadLetter in tests.
	deadLetters []deadLetterCall

	acked []string
	xlen  int64
}

type deadLetterCall struct {
	entryID  string
	attempts int64
	events   int
	err      string
}

func (f *fakeStreamClient) XPendingExt(ctx context.Context, a *redis.XPendingExtArgs) *redis.XPendingExtCmd {
	cmd := redis.NewXPendingExtCmd(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pendingErr != nil {
		cmd.SetErr(f.pendingErr)
		return cmd
	}
	var result []redis.XPendingExt
	if n, ok := f.pendingCounts[a.Start]; ok {
		result = append(result, redis.XPendingExt{ID: a.Start, RetryCount: n})
	}
	cmd.SetVal(result)
	return cmd
}

// DeadLetter implements DeadLetterFunc by recording the call.
func (f *fakeStreamClient) DeadLetter(ctx context.Context, entryID string, events [][]byte, attempts int64, err error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deadLetters = append(f.deadLetters, deadLetterCall{
		entryID:  entryID,
		attempts: attempts,
		events:   len(events),
		err:      err.Error(),
	})
	return nil
}

func (f *fakeStreamClient) deadLetterCalls() []deadLetterCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]deadLetterCall(nil), f.deadLetters...)
}

type claimRound struct {
	messages []redis.XMessage
	next     string
}

func (f *fakeStreamClient) XAdd(ctx context.Context, a *redis.XAddArgs) *redis.StringCmd {
	f.mu.Lock()
	call := len(f.adds)
	f.adds = append(f.adds, a)
	var err error
	if call < len(f.script) {
		err = f.script[call]
	}
	f.mu.Unlock()

	cmd := redis.NewStringCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal(fmt.Sprintf("1700000000000-%d", call))
	}
	return cmd
}

type groupCreateCall struct {
	stream, group, start string
}

func (f *fakeStreamClient) XGroupCreateMkStream(ctx context.Context, stream, group, start string) *redis.StatusCmd {
	f.mu.Lock()
	f.groupCreates = append(f.groupCreates, groupCreateCall{stream: stream, group: group, start: start})
	err := f.groupErr
	f.mu.Unlock()

	cmd := redis.NewStatusCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal("OK")
	}
	return cmd
}

func (f *fakeStreamClient) XReadGroup(ctx context.Context, a *redis.XReadGroupArgs) *redis.XStreamSliceCmd {
	f.mu.Lock()
	defer f.mu.Unlock()

	cmd := redis.NewXStreamSliceCmd(ctx)
	if len(a.Streams) > 1 && a.Streams[1] == "0" {
		// Pending read for this consumer: serve the pending list once.
		if len(f.pending) == 0 {
			cmd.SetErr(redis.Nil)
			return cmd
		}
		messages := f.pending
		f.pending = nil
		cmd.SetVal([]redis.XStream{{Stream: a.Streams[0], Messages: messages}})
		return cmd
	}

	// New (">") read: pop the next scripted round.
	if len(f.reads) > 0 {
		round := f.reads[0]
		f.reads = f.reads[1:]
		cmd.SetVal(round)
		return cmd
	}
	if len(f.readErrors) > 0 {
		err := f.readErrors[0]
		f.readErrors = f.readErrors[1:]
		cmd.SetErr(err)
		return cmd
	}
	cmd.SetErr(redis.Nil)
	return cmd
}

func (f *fakeStreamClient) XAck(ctx context.Context, stream, group string, ids ...string) *redis.IntCmd {
	f.mu.Lock()
	f.acked = append(f.acked, ids...)
	n := int64(len(ids))
	f.mu.Unlock()

	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(n)
	return cmd
}

func (f *fakeStreamClient) XAutoClaim(ctx context.Context, a *redis.XAutoClaimArgs) *redis.XAutoClaimCmd {
	f.mu.Lock()
	f.claims = append(f.claims, *a)
	var round claimRound
	if len(f.claimRounds) > 0 {
		round = f.claimRounds[0]
		f.claimRounds = f.claimRounds[1:]
	}
	f.mu.Unlock()

	cmd := redis.NewXAutoClaimCmd(ctx)
	cmd.SetVal(round.messages, round.next)
	return cmd
}

func (f *fakeStreamClient) claimCalls() []redis.XAutoClaimArgs {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]redis.XAutoClaimArgs(nil), f.claims...)
}

func (f *fakeStreamClient) XLen(ctx context.Context, key string) *redis.IntCmd {
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(f.lenLocked())
	return cmd
}

func (f *fakeStreamClient) lenLocked() int64 {
	return f.xlen
}

func (f *fakeStreamClient) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.adds)
}

func (f *fakeStreamClient) ackedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.acked...)
}

func entryWith(id string, payloads ...string) redis.XMessage {
	values := make(map[string]any, len(payloads))
	for i, p := range payloads {
		values[fmt.Sprintf("ev%d", i)] = p
	}
	return redis.XMessage{ID: id, Values: values}
}

func newTestStreamQueue(client *fakeStreamClient, opts ...StreamOption) *StreamQueue {
	q := &StreamQueue{
		client:        client,
		name:          DefaultStreamName,
		maxLen:        defaultStreamMaxLen,
		group:         DefaultStreamGroup,
		consumer:      "test-consumer",
		claimInterval: defaultClaimInterval,
		claimIdle:     defaultClaimIdleTime,
		maxAttempts:   defaultMaxAttempts,
	}
	for _, opt := range opts {
		opt(q)
	}
	return q
}

func TestStreamPushEncodesBatchAsSingleEntry(t *testing.T) {
	client := &fakeStreamClient{}
	q := newTestStreamQueue(client)

	events := [][]byte{[]byte(`{"id":1}`), []byte(`{"id":2}`), []byte(`{"id":3}`)}
	if err := q.Push(context.Background(), events); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := client.callCount(); got != 1 {
		t.Fatalf("expected exactly one XADD for the batch, got %d", got)
	}

	args := client.adds[0]
	if args.Stream != DefaultStreamName {
		t.Fatalf("expected stream %q, got %q", DefaultStreamName, args.Stream)
	}
	if !args.Approx {
		t.Fatal("expected approximate trimming (MAXLEN ~)")
	}
	if args.MaxLen != defaultStreamMaxLen {
		t.Fatalf("expected default maxlen %d, got %d", defaultStreamMaxLen, args.MaxLen)
	}

	// Values must be ordered ev0..evN field/value pairs carrying the raw
	// event payloads — the consumer recovers batch order from the field name.
	wantPairs := []any{"ev0", []byte(`{"id":1}`), "ev1", []byte(`{"id":2}`), "ev2", []byte(`{"id":3}`)}
	values, ok := args.Values.([]any)
	if !ok {
		t.Fatalf("expected []any values, got %T", args.Values)
	}
	if len(values) != len(wantPairs) {
		t.Fatalf("expected %d values, got %d: %v", len(wantPairs), len(values), values)
	}
	for i, want := range wantPairs {
		got := values[i]
		wantBytes, wantIsBytes := want.([]byte)
		if wantIsBytes {
			// The fake records args before go-redis encodes the wire
			// protocol, so payloads are still raw bytes here.
			gotBytes, ok := got.([]byte)
			if !ok || string(gotBytes) != string(wantBytes) {
				t.Fatalf("value %d: expected payload %q, got %#v", i, string(wantBytes), got)
			}
		} else if got != want {
			t.Fatalf("value %d: expected %#v, got %#v", i, want, got)
		}
	}
}

func TestStreamPushEmptyBatchIsNoop(t *testing.T) {
	client := &fakeStreamClient{}
	q := newTestStreamQueue(client)

	if err := q.Push(context.Background(), nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := client.callCount(); got != 0 {
		t.Fatalf("expected no XADD for empty batch, got %d", got)
	}
}

func TestStreamPushRetriesTransientFailures(t *testing.T) {
	boom := errors.New("connection refused")
	client := &fakeStreamClient{script: []error{boom, boom}}
	q := newTestStreamQueue(client)

	if err := q.Push(context.Background(), [][]byte{[]byte("a")}); err != nil {
		t.Fatalf("expected success after retries, got %v", err)
	}
	if got := client.callCount(); got != 3 {
		t.Fatalf("expected 3 attempts (2 failures + 1 success), got %d", got)
	}
}

func TestStreamPushFailsAfterExhaustedRetries(t *testing.T) {
	boom := errors.New("redis down")
	client := &fakeStreamClient{script: []error{boom, boom, boom, boom}}
	q := newTestStreamQueue(client)

	err := q.Push(context.Background(), [][]byte{[]byte("a"), []byte("b")})
	if err == nil {
		t.Fatal("expected error after exhausted retries")
	}
	if !strings.Contains(err.Error(), "after 3 attempts") {
		t.Fatalf("expected exhausted-retries error, got %v", err)
	}
	if got := client.callCount(); got != 3 {
		t.Fatalf("expected exactly 3 attempts, got %d", got)
	}
}

func TestWithMaxLenOption(t *testing.T) {
	client := &fakeStreamClient{}
	q := newTestStreamQueue(client, WithMaxLen(500))

	if q.maxLen != 500 {
		t.Fatalf("expected maxLen 500, got %d", q.maxLen)
	}
	if err := q.Push(context.Background(), [][]byte{[]byte("a")}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := client.adds[0].MaxLen; got != 500 {
		t.Fatalf("expected XADD maxlen 500, got %d", got)
	}
}

// Compile-time check that the concrete go-redis client satisfies the minimal
// interface the stream transport depends on.
var _ streamClient = (redis.UniversalClient)(nil)

func TestStreamRunAcksOnlyAfterHandlerSuccess(t *testing.T) {
	client := &fakeStreamClient{
		reads: [][]redis.XStream{{
			{Stream: DefaultStreamName, Messages: []redis.XMessage{
				entryWith("1-1", `{"id":1}`, `{"id":2}`),
			}},
		}},
	}
	q := newTestStreamQueue(client)

	ctx, cancel := context.WithCancel(context.Background())
	handlerCalls := 0
	go func() {
		// End the run once the entry has been handed to the handler.
		for {
			client.mu.Lock()
			calls := handlerCalls
			client.mu.Unlock()
			if calls >= 1 {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	err := q.Run(ctx, func(ctx context.Context, events [][]byte) error {
		client.mu.Lock()
		handlerCalls++
		client.mu.Unlock()
		return errors.New("simulated transaction failure")
	})
	if err != nil {
		t.Fatalf("unexpected Run error: %v", err)
	}

	if handlerCalls != 1 {
		t.Fatalf("expected 1 handler call, got %d", handlerCalls)
	}
	if acked := client.ackedIDs(); len(acked) != 0 {
		t.Fatalf("CRITICAL: entry acked despite handler failure: %v", acked)
	}
}

func TestStreamRunAcksAfterHandlerSuccess(t *testing.T) {
	client := &fakeStreamClient{
		reads: [][]redis.XStream{{
			{Stream: DefaultStreamName, Messages: []redis.XMessage{
				entryWith("1-1", `{"id":1}`, `{"id":2}`),
			}},
		}},
	}
	q := newTestStreamQueue(client)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			if len(client.ackedIDs()) > 0 {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	var received []string
	if err := q.Run(ctx, func(ctx context.Context, events [][]byte) error {
		for _, e := range events {
			received = append(received, string(e))
		}
		return nil
	}); err != nil {
		t.Fatalf("unexpected Run error: %v", err)
	}

	if len(received) != 2 || received[0] != `{"id":1}` || received[1] != `{"id":2}` {
		t.Fatalf("expected ordered payloads, got %v", received)
	}
	if acked := client.ackedIDs(); len(acked) != 1 || acked[0] != "1-1" {
		t.Fatalf("expected entry 1-1 acked after success, got %v", acked)
	}
}

func TestStreamRunSkipsUndecodableEntries(t *testing.T) {
	garbage := redis.XMessage{ID: "9-9", Values: map[string]any{"not_ev": "x"}}
	client := &fakeStreamClient{
		reads: [][]redis.XStream{{
			{Stream: DefaultStreamName, Messages: []redis.XMessage{garbage}},
		}},
	}
	q := newTestStreamQueue(client)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			if len(client.ackedIDs()) > 0 {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	if err := q.Run(ctx, func(ctx context.Context, events [][]byte) error {
		t.Fatal("handler must not be called for undecodable entries")
		return nil
	}); err != nil {
		t.Fatalf("unexpected Run error: %v", err)
	}

	if acked := client.ackedIDs(); len(acked) != 1 || acked[0] != "9-9" {
		t.Fatalf("expected undecodable entry acked (skipped), got %v", acked)
	}
}

func TestStreamRunDrainsOwnPendingBeforeNewEntries(t *testing.T) {
	client := &fakeStreamClient{
		pending: []redis.XMessage{entryWith("1-1", `{"id":"pending"}`)},
		reads: [][]redis.XStream{{
			{Stream: DefaultStreamName, Messages: []redis.XMessage{
				entryWith("2-2", `{"id":"new"}`),
			}},
		}},
	}
	q := newTestStreamQueue(client)

	ctx, cancel := context.WithCancel(context.Background())
	var order []string
	go func() {
		for {
			if len(order) >= 2 {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	if err := q.Run(ctx, func(ctx context.Context, events [][]byte) error {
		for _, e := range events {
			order = append(order, string(e))
		}
		return nil
	}); err != nil {
		t.Fatalf("unexpected Run error: %v", err)
	}

	if len(order) != 2 || order[0] != `{"id":"pending"}` || order[1] != `{"id":"new"}` {
		t.Fatalf("expected pending entry before new entries, got %v", order)
	}
}

func TestStreamEnsureGroupCreatesAtStartOfStream(t *testing.T) {
	client := &fakeStreamClient{}
	q := newTestStreamQueue(client, WithGroup("workers"))

	if err := q.EnsureGroup(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(client.groupCreates) != 1 {
		t.Fatalf("expected one group creation, got %d", len(client.groupCreates))
	}
	call := client.groupCreates[0]
	if call.stream != DefaultStreamName || call.group != "workers" {
		t.Fatalf("unexpected group creation: %+v", call)
	}
	// "0-0", not "$": entries produced before the first worker started must
	// not be skipped.
	if call.start != "0-0" {
		t.Fatalf("expected group start 0-0, got %q", call.start)
	}
}

func TestStreamEnsureGroupToleratesBusyGroup(t *testing.T) {
	client := &fakeStreamClient{groupErr: errors.New("BUSYGROUP Consumer Group name already exists")}
	q := newTestStreamQueue(client)

	if err := q.EnsureGroup(context.Background()); err != nil {
		t.Fatalf("BUSYGROUP must not be an error, got %v", err)
	}
}

func TestStreamEnsureGroupSurfacesOtherErrors(t *testing.T) {
	client := &fakeStreamClient{groupErr: errors.New("MOVED 1234")}
	q := newTestStreamQueue(client)

	if err := q.EnsureGroup(context.Background()); err == nil {
		t.Fatal("expected non-BUSYGROUP errors to surface")
	}
}

func TestDecodeStreamEntryRestoresOrder(t *testing.T) {
	// go-redis returns fields as a map; order must come from the numeric
	// suffix, including the ev10 > ev2 case lexicographic sort would break.
	entry := redis.XMessage{
		ID: "1-1",
		Values: map[string]any{
			"ev10": "ten",
			"ev2":  "two",
			"ev0":  "zero",
			"ev1":  "one",
			"junk": "ignored",
			"evx":  "ignored",
		},
	}

	got := decodeStreamEntry(entry)
	want := []string{"zero", "one", "two", "ten"}
	if len(got) != len(want) {
		t.Fatalf("expected %d events, got %d: %v", len(want), len(got), got)
	}
	for i, w := range want {
		if string(got[i]) != w {
			t.Fatalf("event %d: expected %q, got %q", i, w, got[i])
		}
	}
}

func TestClaimOnceReclaimsAndFollowsCursor(t *testing.T) {
	client := &fakeStreamClient{
		claimRounds: []claimRound{
			{messages: []redis.XMessage{entryWith("5-0", `{"id":1}`)}, next: "5-0"},
			{messages: nil, next: "0-0"},
		},
	}
	q := newTestStreamQueue(client)

	var reclaimed []string
	if err := q.claimOnce(context.Background(), func(ctx context.Context, events [][]byte) error {
		for _, e := range events {
			reclaimed = append(reclaimed, string(e))
		}
		return nil
	}); err != nil {
		t.Fatalf("claimOnce: %v", err)
	}

	if len(reclaimed) != 1 || reclaimed[0] != `{"id":1}` {
		t.Fatalf("expected reclaimed entry handed to handler, got %v", reclaimed)
	}
	if acked := client.ackedIDs(); len(acked) != 1 || acked[0] != "5-0" {
		t.Fatalf("expected reclaimed entry acked after success, got %v", acked)
	}

	// The sweep must follow the cursor: first call from 0-0, second from
	// the returned cursor, stopping when Redis reports 0-0.
	calls := client.claimCalls()
	if len(calls) != 2 {
		t.Fatalf("expected 2 XAUTOCLAIM calls, got %d", len(calls))
	}
	if calls[0].Start != "0-0" || calls[1].Start != "5-0" {
		t.Fatalf("expected cursor follow 0-0 -> 5-0, got %q -> %q", calls[0].Start, calls[1].Start)
	}
	if calls[0].Consumer != "test-consumer" || calls[0].MinIdle != defaultClaimIdleTime {
		t.Fatalf("unexpected claim args: %+v", calls[0])
	}
}

func TestClaimOnceLeavesFailuresUnacked(t *testing.T) {
	client := &fakeStreamClient{
		claimRounds: []claimRound{
			{messages: []redis.XMessage{entryWith("5-0", `{"id":1}`)}, next: "0-0"},
		},
	}
	q := newTestStreamQueue(client)

	if err := q.claimOnce(context.Background(), func(ctx context.Context, events [][]byte) error {
		return errors.New("still failing")
	}); err != nil {
		t.Fatalf("claimOnce: %v", err)
	}

	if acked := client.ackedIDs(); len(acked) != 0 {
		t.Fatalf("reclaimed entry with failing handler must not be acked, got %v", acked)
	}
}

func TestClaimOnceSkipsTrimmedPlaceholders(t *testing.T) {
	deleted := redis.XMessage{ID: "", Values: nil} // trimmed-out PEL placeholder
	client := &fakeStreamClient{
		claimRounds: []claimRound{
			{messages: []redis.XMessage{deleted, entryWith("7-0", `{"id":2}`)}, next: "0-0"},
		},
	}
	q := newTestStreamQueue(client)

	called := 0
	if err := q.claimOnce(context.Background(), func(ctx context.Context, events [][]byte) error {
		called++
		return nil
	}); err != nil {
		t.Fatalf("claimOnce: %v", err)
	}

	if called != 1 {
		t.Fatalf("expected only the live entry handed to handler, got %d calls", called)
	}
	if acked := client.ackedIDs(); len(acked) != 1 || acked[0] != "7-0" {
		t.Fatalf("expected only live entry acked, got %v", acked)
	}
}

func TestClaimOptionsDefaultsAndOverrides(t *testing.T) {
	client := &fakeStreamClient{}
	q := newTestStreamQueue(client)
	if q.claimInterval != 30*time.Second || q.claimIdle != 60*time.Second {
		t.Fatalf("expected default 30s/60s, got %s/%s", q.claimInterval, q.claimIdle)
	}

	q = newTestStreamQueue(client, WithClaimInterval(5*time.Second), WithClaimIdleTime(10*time.Second))
	if q.claimInterval != 5*time.Second || q.claimIdle != 10*time.Second {
		t.Fatalf("expected overrides 5s/10s, got %s/%s", q.claimInterval, q.claimIdle)
	}
}

func TestRunWatchdogReclaimsStuckEntries(t *testing.T) {
	client := &fakeStreamClient{
		// No new (">") entries; the only work arrives via XAUTOCLAIM.
		claimRounds: []claimRound{
			{messages: []redis.XMessage{entryWith("1-1", `{"id":1}`)}, next: "0-0"},
		},
	}
	q := newTestStreamQueue(client,
		WithClaimInterval(20*time.Millisecond),
		WithClaimIdleTime(time.Millisecond),
	)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			if len(client.ackedIDs()) > 0 {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	if err := q.Run(ctx, func(ctx context.Context, events [][]byte) error { return nil }); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if acked := client.ackedIDs(); len(acked) != 1 || acked[0] != "1-1" {
		t.Fatalf("expected watchdog to reclaim and ack entry 1-1, got %v", acked)
	}
}

func TestRetryPolicyPermanentBelowBudgetStaysPending(t *testing.T) {
	client := &fakeStreamClient{
		pendingCounts: map[string]int64{"1-1": 2}, // second delivery, budget 3
	}
	q := newTestStreamQueue(client, WithDeadLetter(func(ctx context.Context, entryID string, events [][]byte, attempts int64, err error) error {
		t.Fatal("dead-letter must not fire below the attempt budget")
		return nil
	}))

	entry := entryWith("1-1", `{"id":1}`)
	q.processEntry(context.Background(), entry, func(ctx context.Context, events [][]byte) error {
		return errors.New("permanent batch failure")
	})

	if acked := client.ackedIDs(); len(acked) != 0 {
		t.Fatalf("entry below budget must stay pending, got acks %v", acked)
	}
}

func TestRetryPolicyPermanentAtBudgetDeadLettersThenAcks(t *testing.T) {
	client := &fakeStreamClient{
		pendingCounts: map[string]int64{"1-1": 3}, // third delivery: budget spent
	}
	q := newTestStreamQueue(client, WithDeadLetter(client.DeadLetter))

	entry := entryWith("1-1", `{"a":1}`, `{"b":2}`)
	q.processEntry(context.Background(), entry, func(ctx context.Context, events [][]byte) error {
		return errors.New("permanent batch failure")
	})

	calls := client.deadLetterCalls()
	if len(calls) != 1 {
		t.Fatalf("expected one dead-letter call, got %d", len(calls))
	}
	if calls[0].entryID != "1-1" || calls[0].attempts != 3 || calls[0].events != 2 {
		t.Fatalf("unexpected dead-letter call: %+v", calls[0])
	}
	if !strings.Contains(calls[0].err, "permanent batch failure") {
		t.Fatalf("dead-letter reason must carry the failure: %+v", calls[0])
	}
	if acked := client.ackedIDs(); len(acked) != 1 || acked[0] != "1-1" {
		t.Fatalf("exhausted entry must be acked after dead-lettering, got %v", acked)
	}
}

func TestRetryPolicyTransientNeverDeadLetters(t *testing.T) {
	// The critical backlog protection: an infrastructure outage lasting
	// far beyond the attempt budget must never dump valid events into the
	// DLQ. Delivery count is way past the budget; the error is transient.
	client := &fakeStreamClient{
		pendingCounts: map[string]int64{"1-1": 47},
	}
	q := newTestStreamQueue(client, WithDeadLetter(func(ctx context.Context, entryID string, events [][]byte, attempts int64, err error) error {
		t.Fatal("transient failures must never dead-letter")
		return nil
	}))

	entry := entryWith("1-1", `{"id":1}`)
	q.processEntry(context.Background(), entry, func(ctx context.Context, events [][]byte) error {
		return &pgconn.PgError{Code: "08006", Message: "connection terminated"}
	})

	if acked := client.ackedIDs(); len(acked) != 0 {
		t.Fatalf("transient failure must stay pending for retry, got acks %v", acked)
	}
}

func TestRetryPolicyDeadLetterFailureKeepsPending(t *testing.T) {
	client := &fakeStreamClient{
		pendingCounts: map[string]int64{"1-1": 3},
	}
	q := newTestStreamQueue(client, WithDeadLetter(func(ctx context.Context, entryID string, events [][]byte, attempts int64, err error) error {
		return errors.New("DLQ write failed")
	}))

	entry := entryWith("1-1", `{"id":1}`)
	q.processEntry(context.Background(), entry, func(ctx context.Context, events [][]byte) error {
		return errors.New("permanent batch failure")
	})

	if acked := client.ackedIDs(); len(acked) != 0 {
		t.Fatalf("entry whose DLQ write failed must stay pending, got acks %v", acked)
	}
}

func TestRetryPolicyDeliveryCountLookupFailureRetries(t *testing.T) {
	client := &fakeStreamClient{
		pendingErr: errors.New("xpending unavailable"),
	}
	q := newTestStreamQueue(client, WithDeadLetter(func(ctx context.Context, entryID string, events [][]byte, attempts int64, err error) error {
		t.Fatal("must not dead-letter when the attempt count is unknown")
		return nil
	}))

	entry := entryWith("1-1", `{"id":1}`)
	q.processEntry(context.Background(), entry, func(ctx context.Context, events [][]byte) error {
		return errors.New("permanent batch failure")
	})

	if acked := client.ackedIDs(); len(acked) != 0 {
		t.Fatalf("unknown attempt count must conservatively stay pending, got acks %v", acked)
	}
}

func TestWithMaxAttemptsOption(t *testing.T) {
	client := &fakeStreamClient{}
	q := newTestStreamQueue(client)
	if q.maxAttempts != 3 {
		t.Fatalf("expected default maxAttempts 3, got %d", q.maxAttempts)
	}
	q = newTestStreamQueue(client, WithMaxAttempts(5))
	if q.maxAttempts != 5 {
		t.Fatalf("expected maxAttempts 5, got %d", q.maxAttempts)
	}
	q = newTestStreamQueue(client, WithMaxAttempts(0))
	if q.maxAttempts != 3 {
		t.Fatalf("zero must fall back to default, got %d", q.maxAttempts)
	}
}

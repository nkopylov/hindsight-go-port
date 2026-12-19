package pool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

func TestIsRetryable(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{&pgconn.PgError{Code: "40P01"}, true},
		{fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: "53300"}), true},
		{&pgconn.PgError{Code: "23505"}, false},
		{&pgconn.PgError{Code: "57014"}, false},
		{fmt.Errorf("%w: x", ErrAcquireTimeout), true},
		{context.DeadlineExceeded, true},
		{context.Canceled, false},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, true},
		{syscall.ECONNRESET, true},
		{io.ErrUnexpectedEOF, true},
		{net.ErrClosed, true},
		{errors.New("syntax"), false},
	} {
		if got := IsRetryable(c.err); got != c.want {
			t.Errorf("IsRetryable(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// Equal jitter: half of min(0.5·2^attempt, 5) fixed, half random.
func TestRetryBackoff(t *testing.T) {
	var slept []time.Duration
	defer func(r func() float64, s func(context.Context, time.Duration) error) { randFloat, sleep = r, s }(randFloat, sleep)
	randFloat = func() float64 { return 1 }
	sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	calls := 0
	deadlock := &pgconn.PgError{Code: "40P01"}
	err := Retry(context.Background(), 5, func(context.Context) error { calls++; return deadlock })
	if !errors.Is(err, deadlock) || calls != 6 {
		t.Fatalf("err %v after %d calls", err, calls)
	}
	want := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second}
	if !slices.Equal(slept, want) {
		t.Errorf("slept %v, want %v", slept, want)
	}
	randFloat = func() float64 { return 0 }
	if d := backoffDelay(0, defaultBaseDelay, defaultMaxDelay); d != 250*time.Millisecond {
		t.Errorf("floor %v", d)
	}

	calls = 0
	if err := Retry(context.Background(), 3, func(context.Context) error { calls++; return errors.New("bad sql") }); err == nil || calls != 1 {
		t.Errorf("non-retryable: %v after %d calls", err, calls)
	}
	calls = 0
	if err := Retry(context.Background(), 3, func(context.Context) error {
		calls++
		if calls == 2 {
			return nil
		}
		return io.EOF
	}); err != nil || calls != 2 {
		t.Errorf("recovered: %v after %d calls", err, calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls = 0
	if err := Retry(ctx, 3, func(context.Context) error { calls++; return io.EOF }); calls != 1 || err == nil {
		t.Errorf("cancelled: %v after %d calls", err, calls)
	}
}

func TestSessionSettings(t *testing.T) {
	gather := 0
	s := &config.StaticConfig{AnnIterativeScan: true, AnnMaxScanTuples: 4000, DBStatementTimeout: 600,
		EntityTrgmSimilarityThreshold: 0.3, EntityMergeMinSimilarity: 0.3, DBMaxParallelWorkersPerGather: &gather}
	want := []Setting{{"hnsw.ef_search", "200"}, {"hnsw.iterative_scan", "strict_order"}, {"hnsw.max_scan_tuples", "4000"},
		{"statement_timeout", "600s"}, {"pg_trgm.similarity_threshold", "0.3"}, {"jit", "off"},
		{"max_parallel_workers_per_gather", "0"}, {"hindsight.embedding_model", "openai:m:1536"}}
	if got := SessionSettings(s, "openai:m:1536"); !slices.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	s = &config.StaticConfig{EntityTrgmSimilarityThreshold: 0.1, EntityMergeMinSimilarity: 0.7}
	want = []Setting{{"hnsw.ef_search", "200"}, {"pg_trgm.similarity_threshold", "0.7"}, {"jit", "off"}, {"hindsight.embedding_model", "x"}}
	if got := SessionSettings(s, "x"); !slices.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

// TestRetryIfDeadlock ports test_db_utils' retry_if=is_deadlock cases (bff870f88).
func TestRetryIfDeadlock(t *testing.T) {
	defer func(s func(context.Context, time.Duration) error) { sleep = s }(sleep)
	sleep = func(context.Context, time.Duration) error { return nil }
	calls := 0
	if err := RetryIf(context.Background(), 3, IsDeadlock, func(context.Context) error {
		calls++
		if calls == 1 {
			return &pgconn.PgError{Code: "40P01"}
		}
		return nil
	}); err != nil || calls != 2 {
		t.Errorf("deadlock: %v after %d calls", err, calls)
	}
	calls = 0
	if err := RetryIf(context.Background(), 3, IsDeadlock, func(context.Context) error {
		calls++
		return context.DeadlineExceeded
	}); !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Errorf("timeout: %v after %d calls", err, calls)
	}
}

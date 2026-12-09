package scenario

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

// Querier is the part of *pgx.Conn the runner needs.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Quiescer decides when the server has nothing left to do (14 §7.7): no proxy request for Idle,
// no pending/processing row in async_operations, and the row counts of every table of the schema
// unchanged between two consecutive quiet polls Poll apart.
type Quiescer struct {
	DB       Querier
	Schema   string
	Proxy    func() replay.Idle // nil: no proxy
	Now      func() (time.Time, error)
	Poll     time.Duration // default 300 ms
	Idle     time.Duration // default 300 ms
	Timeout  time.Duration // default 10 min, on the monotonic clock (R5)
	Progress func(string)  // optional: called with the busy state when it changes
	// RealClock: a pending row with a future next_retry_at becomes ready by itself, so it is busy.
	RealClock bool
	// Held operation types (Runner.Held): their pending rows are settled.
	Held []string
}

// WaitOptions relax what counts as quiet.
type WaitOptions struct {
	AllowPending bool // the worker is off (WORKER_ENABLED=false): pending rows never drain
	// AllowFutureRetry: pending rows with next_retry_at after the clock file are settled, not fatal, and
	// so are pending rows without a task payload (a batch parent waiting for such a child), which no claim takes.
	AllowFutureRetry bool
	Parked           bool // wait_until_parked: AllowFutureRetry, and the parked rows are reported
	AllowHeld        bool // a request held at a barrier counts as settled instead of failing the wait
}

// Op is a non-terminal async_operations row.
type Op struct {
	ID           string     `json:"operation_id"`
	Type         string     `json:"operation_type"`
	Status       string     `json:"status"`
	NextRetryAt  *time.Time `json:"next_retry_at,omitempty"`
	RetryCount   int        `json:"retry_count"`
	ErrorMessage string     `json:"error_message,omitempty"`
	NoPayload    bool       `json:"no_payload,omitempty"`
}

// FutureRetryError reports pending rows that a frozen clock never makes ready
// (07 §3.5, §4.2-4.3, F8): the run fails at once instead of timing out.
type FutureRetryError struct {
	Now time.Time
	Ops []Op
}

func (e *FutureRetryError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d pending operation(s) wait for next_retry_at after the clock file (%s); a scenario that tests retries needs advance_clock_past_retry:",
		len(e.Ops), clock.Format(e.Now))
	for _, op := range e.Ops {
		msg := op.ErrorMessage
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		fmt.Fprintf(&b, "\n  operation=%s id=%s next_retry_at=%s retry_count=%d error_message=%q",
			op.Type, op.ID, clock.Format(*op.NextRetryAt), op.RetryCount, msg)
	}
	return b.String()
}

// ErrNotQuiescent is wrapped by Wait when the timeout expires.
var ErrNotQuiescent = errors.New("not quiescent")

// Wait polls until the server is quiescent.
func (q *Quiescer) Wait(ctx context.Context, o WaitOptions) error {
	_, err := q.wait(ctx, o)
	return err
}

// WaitParked waits until the server is parked (wait_until_parked): no proxy request in flight, no
// processing row, and no pending row a claim could take. It returns the parked pending rows: those
// with a next_retry_at after the clock file or without a task payload. With no processing row, a
// ready row blocked by a serialization peer has an older ready peer, which a claim could take, so
// the serialization predicates need no separate check.
func (q *Quiescer) WaitParked(ctx context.Context, allowPending bool) ([]Op, error) {
	return q.wait(ctx, WaitOptions{AllowPending: allowPending, Parked: true})
}

// ErrBarrierHeld is wrapped by a wait that finds a proxy request held at a barrier: nothing goes
// quiet until a release step lets it go.
var ErrBarrierHeld = errors.New("request held at an hsreplay barrier")

func (q *Quiescer) wait(ctx context.Context, o WaitOptions) ([]Op, error) {
	o.AllowFutureRetry = o.AllowFutureRetry || o.Parked
	poll, idle, timeout := q.Poll, q.Idle, q.Timeout
	if poll == 0 {
		poll = 300 * time.Millisecond
	}
	if idle == 0 {
		idle = 300 * time.Millisecond
	}
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	start := clock.MonoNow()
	var prev map[string]int64
	prevQuiet := false
	lastState := ""
	for {
		now, err := q.Now()
		if err != nil {
			return nil, err
		}
		ops, err := q.busyOps(ctx)
		if err != nil {
			return nil, err
		}
		var future, parked []Op
		busy := []string{}
		for _, op := range ops {
			switch {
			case op.Status == "pending" && slices.Contains(q.Held, op.Type):
			case op.Status == "pending" && op.NextRetryAt != nil && op.NextRetryAt.After(now):
				switch {
				case o.Parked:
					parked = append(parked, op)
				case q.RealClock && !o.AllowFutureRetry:
					busy = append(busy, op.Type+"/pending-retry")
				case !o.AllowFutureRetry:
					future = append(future, op)
				}
			case op.Status == "pending" && o.AllowFutureRetry && op.NoPayload:
				parked = append(parked, op)
			case op.Status == "pending" && o.AllowPending:
			default:
				busy = append(busy, op.Type+"/"+op.Status)
			}
		}
		if len(future) > 0 {
			return nil, &FutureRetryError{Now: now, Ops: future}
		}
		counts, err := q.rowCounts(ctx)
		if err != nil {
			return nil, err
		}
		proxyQuiet := true
		if q.Proxy != nil {
			st := q.Proxy()
			if st.Held > 0 && !o.AllowHeld {
				return nil, fmt.Errorf("%w: %d request(s); release the barrier before waiting", ErrBarrierHeld, st.Held)
			}
			// IdleMS stays 0 while a held request is in flight; the two equal polls below stand in for it.
			proxyQuiet = st.InFlight == st.Held && (st.Held > 0 || time.Duration(st.IdleMS)*time.Millisecond >= idle)
		}
		quiet := proxyQuiet && len(busy) == 0
		if quiet && prevQuiet && maps.Equal(prev, counts) {
			return parked, nil
		}
		state := fmt.Sprintf("proxy_quiet=%t busy=%v", proxyQuiet, busy)
		if q.Progress != nil && state != lastState {
			q.Progress(state)
		}
		lastState = state
		if clock.Since(start) > timeout {
			return nil, fmt.Errorf("%w after %s: %s", ErrNotQuiescent, timeout, state)
		}
		prev, prevQuiet = counts, quiet
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}

func (q *Quiescer) busyOps(ctx context.Context) ([]Op, error) {
	rows, err := q.DB.Query(ctx, `SELECT operation_id::text, operation_type, status, next_retry_at, retry_count,
		coalesce(error_message, ''), task_payload IS NULL FROM `+pgx.Identifier{q.Schema, "async_operations"}.Sanitize()+`
		WHERE status IN ('pending', 'processing') ORDER BY created_at, operation_id`)
	if err != nil {
		return nil, fmt.Errorf("async_operations: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Op, error) {
		var op Op
		err := r.Scan(&op.ID, &op.Type, &op.Status, &op.NextRetryAt, &op.RetryCount, &op.ErrorMessage, &op.NoPayload)
		return op, err
	})
}

// MaxPendingRetry returns the latest next_retry_at of pending rows not held, or false if there is none.
func (q *Quiescer) MaxPendingRetry(ctx context.Context) (time.Time, bool, error) {
	var t *time.Time
	err := q.DB.QueryRow(ctx, `SELECT max(next_retry_at) FROM `+pgx.Identifier{q.Schema, "async_operations"}.Sanitize()+
		` WHERE status = 'pending' AND operation_type <> ALL($1::text[])`, append([]string{}, q.Held...)).Scan(&t)
	if err != nil || t == nil {
		return time.Time{}, false, err
	}
	return *t, true, nil
}

func (q *Quiescer) rowCounts(ctx context.Context) (map[string]int64, error) {
	tables, err := Tables(ctx, q.DB, q.Schema)
	if err != nil {
		return nil, err
	}
	if len(tables) == 0 {
		return map[string]int64{}, nil
	}
	parts := make([]string, len(tables))
	for i, t := range tables {
		parts[i] = fmt.Sprintf("SELECT %d, count(*) FROM %s", i, pgx.Identifier{q.Schema, t}.Sanitize())
	}
	rows, err := q.DB.Query(ctx, strings.Join(parts, " UNION ALL "))
	if err != nil {
		return nil, fmt.Errorf("row counts: %w", err)
	}
	counts := map[string]int64{}
	var i int
	var n int64
	_, err = pgx.ForEachRow(rows, []any{&i, &n}, func() error {
		counts[tables[i]] = n
		return nil
	})
	return counts, err
}

// Tables lists the ordinary tables of schema, sorted.
func Tables(ctx context.Context, db Querier, schema string) ([]string, error) {
	rows, err := db.Query(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = $1`, schema)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

//go:build integration

package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
)

// upEnv is the private schema the ported test_worker.py tests run in: every table the tests
// name resolves into it, and it is emptied before each subtest.
type upEnv struct {
	t      *testing.T
	ctx    context.Context
	url    string
	db     *pool.Pool
	schema string
	table  string
	banks  atomic.Int64
}

func newUpEnv(t *testing.T, url, schemaName string, also ...string) *upEnv {
	t.Helper()
	ctx := context.Background()
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: append(append([]string{}, also...), schemaName),
		Configured: schemaName, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 2, MaxSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return &upEnv{t: t, ctx: ctx, url: url, db: db, schema: schemaName, table: fq.TableExplicit("async_operations", schemaName)}
}

// sub runs fn as a subtest on an emptied operations table.
func (e *upEnv) sub(name string, fn func(t *testing.T)) {
	e.t.Run(name, func(t *testing.T) {
		prev := e.t
		e.t = t
		defer func() { e.t = prev }()
		e.exec(`DELETE FROM ` + e.table)
		fn(t)
	})
}

func (e *upEnv) exec(q string, args ...any) {
	e.t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(e.ctx, q, args...); err != nil {
		e.t.Fatalf("%v\n%s", err, q)
	}
}

func (e *upEnv) scan(q string, args []any, dest ...any) {
	e.t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	if err := c.QueryRow(e.ctx, q, args...).Scan(dest...); err != nil {
		e.t.Fatalf("%v\n%s", err, q)
	}
}

func (e *upEnv) count(where string, args ...any) int {
	e.t.Helper()
	var n int
	e.scan(`SELECT count(*) FROM `+e.table+` WHERE `+where, args, &n)
	return n
}

// tableOf is table in the env's schema.
func (e *upEnv) tableOf(table string) string { return fq.TableExplicit(table, e.schema) }

// bank upserts a new bank and returns its id.
func (e *upEnv) bank() string {
	e.t.Helper()
	id := fmt.Sprintf("test-worker-%08d", e.banks.Add(1))
	e.ensureBank(id)
	return id
}

func (e *upEnv) ensureBank(id string) {
	e.t.Helper()
	e.exec(`INSERT INTO `+e.tableOf("banks")+` (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, id)
}

// op is one async_operations row; empty fields take the column default (NULL payload, NULL
// worker, '{}' metadata).
type op struct {
	ID, Bank, Type, Status string
	Payload                any
	Worker                 string
	Metadata               any
	Retry                  *int
	ClaimedNow             bool
	// NextRetry and ClaimedAt are SQL expressions.
	NextRetry, ClaimedAt string
	// CreatedAgo sets created_at that many seconds back.
	CreatedAgo int
	Key        string
}

func jsonText(t *testing.T, v any) *string {
	t.Helper()
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return &x
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	return &s
}

func (e *upEnv) insert(o op) string {
	e.t.Helper()
	if o.ID == "" {
		o.ID = ids.NewUUID().String()
	}
	if o.Type == "" {
		o.Type = "test"
	}
	if o.Status == "" {
		o.Status = "pending"
	}
	md := jsonText(e.t, o.Metadata)
	if md == nil {
		empty := "{}"
		md = &empty
	}
	var worker, key *string
	if o.Worker != "" {
		worker = &o.Worker
	}
	if o.Key != "" {
		key = &o.Key
	}
	claimed := "NULL"
	switch {
	case o.ClaimedAt != "":
		claimed = o.ClaimedAt
	case o.ClaimedNow:
		claimed = "now()"
	}
	next := "NULL"
	if o.NextRetry != "" {
		next = o.NextRetry
	}
	e.exec(`INSERT INTO `+e.table+` (operation_id, bank_id, operation_type, status, task_payload, worker_id,
		result_metadata, retry_count, claimed_at, next_retry_at, created_at, serialization_key)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7::jsonb, COALESCE($8::int, 0), `+claimed+`, `+next+`,
		now() - make_interval(secs => $9::int), $10)`,
		o.ID, o.Bank, o.Type, o.Status, jsonText(e.t, o.Payload), worker, *md, o.Retry, o.CreatedAgo, key)
	return o.ID
}

// opState is the columns the tests assert on.
type opState struct {
	Status       string
	Worker       *string
	ClaimedAt    *time.Time
	Retry        int
	ErrorMessage *string
	NextRetryAt  *time.Time
	Metadata     map[string]any
	CompletedAt  *time.Time
	UpdatedAt    time.Time
	Payload      map[string]any
}

func (e *upEnv) state(id string) opState {
	e.t.Helper()
	var s opState
	var md, payload *string
	e.scan(`SELECT status, worker_id, claimed_at, COALESCE(retry_count, 0), error_message, next_retry_at,
		result_metadata::text, completed_at, updated_at, task_payload::text FROM `+e.table+` WHERE operation_id = $1`,
		[]any{id}, &s.Status, &s.Worker, &s.ClaimedAt, &s.Retry, &s.ErrorMessage, &s.NextRetryAt, &md, &s.CompletedAt, &s.UpdatedAt, &payload)
	for _, p := range []struct {
		text *string
		into *map[string]any
	}{{md, &s.Metadata}, {payload, &s.Payload}} {
		if p.text != nil {
			if err := json.Unmarshal([]byte(*p.text), p.into); err != nil {
				e.t.Fatal(err)
			}
		}
	}
	return s
}

func (e *upEnv) status(id string) string { return e.state(id).Status }

func (e *upEnv) exists(id string) bool {
	e.t.Helper()
	return e.count(`operation_id = $1`, id) == 1
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// poller is a worker of the env's schema with the upstream poller's defaults (10 slots, 2 of
// them reserved for consolidation); exec nil completes every task.
func (e *upEnv) poller(workerID string, exec func(ctx context.Context, t *Task) error) *Poller {
	if exec == nil {
		exec = func(context.Context, *Task) error { return nil }
	}
	p := &Poller{Pool: e.db, Clock: clock.Real{}, WorkerID: workerID, Schema: e.schema, PollInterval: 50 * time.Millisecond,
		MaxSlots: 10, Reservations: []queue.Reservation{{Type: "consolidation", Limit: 2}}, Execute: exec, BackpressureDefer: 120 * time.Second, Uniform: NoJitter}
	return p
}

// task is a claimed task built from a payload, the way the tests hand one to the poller.
func (e *upEnv) task(id, bank, opType string, payload any) *Task {
	e.t.Helper()
	m, err := parsePayload(*jsonText(e.t, payload))
	if err != nil {
		e.t.Fatal(err)
	}
	return &Task{OperationID: id, OperationType: opType, BankID: bank, Schema: e.schema, Payload: m}
}

// claim runs one claim cycle with nothing in flight.
func (e *upEnv) claim(p *Poller) []*Task {
	e.t.Helper()
	got, err := p.ClaimBatchInFlight(e.ctx, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

func claimedIDs(ts []*Task) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.OperationID
	}
	return out
}

func hasID(ts []*Task, id string) bool {
	for _, t := range ts {
		if t.OperationID == id {
			return true
		}
	}
	return false
}

// reclaim runs the poller's recovery of its own rows with a cutoff of now.
func (e *upEnv) reclaim(p *Poller, cutoff *time.Time) int {
	e.t.Helper()
	n, err := queue.ReclaimOwnProcessingTasks(e.ctx, e.db, e.table, p.WorkerID, p.recoveryMaxRetries(), cutoff)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// waitStatus polls until the row is in status or timeout passes; it returns the last state.
func (e *upEnv) waitStatus(id, status string, timeout time.Duration) opState {
	e.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		s := e.state(id)
		if s.Status == status || time.Now().After(deadline) {
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// tx runs fn in a transaction of its own connection.
func (e *upEnv) tx(fn func(ctx context.Context, c pgx.Tx) error) {
	e.t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	t, err := c.Raw().Begin(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := fn(e.ctx, t); err != nil {
		_ = t.Rollback(e.ctx)
		e.t.Fatal(err)
	}
	if err := t.Commit(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

func lines(ls []string, prefix string) []string {
	var out []string
	for _, l := range ls {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

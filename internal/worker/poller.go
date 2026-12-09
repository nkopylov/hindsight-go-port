package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/retain/fold"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// recoveryMaxRetries is the recovery cap: the embedded worker never passes the configured one.
const recoveryMaxRetries = 3

// Task is one claimed operation with the operations folded into its execution. Payload is the
// task payload with the row's bank_id, operation_id, operation_type, _retry_count and
// _operation_id written over it.
type Task struct {
	OperationID   string
	OperationType string
	BankID        string
	Schema        string
	RetryCount    int
	Payload       *pyjson.OrderedMap
	Folded        []string
}

// AllOperationIDs is the primary operation, then the folded ones.
func (t *Task) AllOperationIDs() []string { return append([]string{t.OperationID}, t.Folded...) }

// Poller claims operations of one schema and runs each on a goroutine of its own, up to
// MaxSlots at once.
type Poller struct {
	Pool         *pool.Pool
	Clock        clock.Clock
	WorkerID     string
	Schema       string
	PollInterval time.Duration
	MaxSlots     int
	Reservations []queue.Reservation
	Priority     config.BankPriority
	TokenBudget  int
	CountTokens  func(string) int
	Execute      func(ctx context.Context, t *Task) error
	// Allow narrows the claim; nil claims every operation.
	Allow *queue.Allow
	// Uniform draws the jitter of deferrals; nil draws from math/rand.
	Uniform           Uniform
	BackpressureDefer time.Duration
	// OnWallTimeout tells the engine about a task the worker failed without it seeing the error.
	OnWallTimeout func(ctx context.Context, t *Task, message, stage string)
	// Config supplies the wall-clock ceilings of the task types; nil runs every task unbounded.
	Config *config.StaticConfig

	mu         sync.Mutex
	inFlight   int
	byType     map[string]int
	slotFreed  chan struct{}
	bankCursor string
	routine    *bool
	claimed    bool
	tasks      sync.WaitGroup
	recovery   sync.WaitGroup
	taskCtx    context.Context
	cancelTask context.CancelFunc

	monoNow     func() time.Time
	sleep       func(ctx context.Context, d time.Duration)
	exitProcess func()
	timers      clock.Timers
	rows        rowWriter
}

// rowWriter is the poller's terminal statements on one operation row.
type rowWriter interface {
	completed(ctx context.Context, id string) error
	failed(ctx context.Context, id, msg string) error
	retry(ctx context.Context, id string, at time.Time, msg string) error
	deferred(ctx context.Context, id string, at time.Time, msg string, metadata *pyjson.OrderedMap) error
}

type queueRows struct{ p *Poller }

func (q queueRows) completed(ctx context.Context, id string) error {
	return queue.MarkCompleted(ctx, q.p.Pool, q.p.table(), id)
}

func (q queueRows) failed(ctx context.Context, id, msg string) error {
	return queue.MarkFailed(ctx, q.p.Pool, q.p.table(), id, msg)
}

func (q queueRows) retry(ctx context.Context, id string, at time.Time, msg string) error {
	return queue.ScheduleRetry(ctx, q.p.Pool, q.p.table(), id, at, msg)
}

func (q queueRows) deferred(ctx context.Context, id string, at time.Time, msg string, metadata *pyjson.OrderedMap) error {
	return queue.Defer(ctx, q.p.Pool, q.p.table(), id, at, msg, metadata)
}

// New is the worker of e's schema; exec runs a claimed task.
func New(e *engine.Engine, workerID string, exec func(ctx context.Context, t *Task) error) (*Poller, error) {
	s := &e.Config.Static
	enc, err := tokenizer.Get(s.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	schema := s.DatabaseSchema
	if schema == "public" {
		schema = ""
	}
	var res []queue.Reservation
	for _, t := range config.WorkerSlotTypes() {
		if n := s.WorkerSlotReservations[t]; n > 0 {
			res = append(res, queue.Reservation{Type: t, Limit: n})
		}
	}
	return &Poller{Pool: e.Pool, Clock: e.Clock, WorkerID: workerID, Schema: schema,
		PollInterval: time.Duration(s.WorkerPollIntervalMs) * time.Millisecond, MaxSlots: s.WorkerMaxSlots,
		Reservations: res, Priority: s.WorkerConsolidationBankPriority, TokenBudget: s.RetainBatchTokens,
		CountTokens: enc.Count, Execute: exec, BackpressureDefer: time.Duration(s.BackpressureDeferSeconds) * time.Second,
		Config: s}, nil
}

func (p *Poller) table() string { return fq.TableExplicit("async_operations", p.Schema) }

// Run reads the database clock, recovers this worker's stale rows in the background and polls
// until ctx is done. Tasks keep running after that; Shutdown drains them.
func (p *Poller) Run(ctx context.Context) error {
	p.byType = map[string]int{}
	p.slotFreed = make(chan struct{}, 1)
	p.taskCtx, p.cancelTask = context.WithCancel(context.WithoutCancel(ctx))
	started, err := queue.DBNowUTC(ctx, p.Pool)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Worker %s failed to start polling: %v", p.WorkerID, err))
		return err
	}
	p.recovery.Add(1)
	go func() {
		defer p.recovery.Done()
		p.recover(ctx, started)
	}()
	slog.InfoContext(ctx, fmt.Sprintf("Worker %s starting polling loop (max_slots=%d, shared_pool=%d)", p.WorkerID, p.MaxSlots, p.sharedPool()))
	for ctx.Err() == nil {
		select {
		case <-p.slotFreed:
		default:
		}
		tasks, err := p.claimBatch(ctx)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			slog.ErrorContext(ctx, fmt.Sprintf("Worker %s error in polling loop: %s", p.WorkerID, FormatTaskError(err)))
			wait(ctx, nil, time.Second)
			continue
		}
		if len(tasks) > 0 {
			slog.InfoContext(ctx, fmt.Sprintf("Worker %s claimed %d tasks", p.WorkerID, len(tasks)))
			for _, t := range tasks {
				p.start(t)
			}
			continue
		}
		wait(ctx, p.slotFreed, p.PollInterval)
	}
	return nil
}

func wait(ctx context.Context, wake <-chan struct{}, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-wake:
	case <-t.C:
	}
}

func (p *Poller) recover(ctx context.Context, claimedBefore time.Time) {
	table := p.table()
	n, err := queue.RecoverBatchOperations(ctx, p.Pool, table, claimedBefore)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to recover batch operations for schema %s: %v", table, err))
	}
	m, err := queue.ReclaimOwnProcessingTasks(ctx, p.Pool, table, p.WorkerID, recoveryMaxRetries, &claimedBefore)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Worker %s failed to recover tasks for schema %s: %v", p.WorkerID, table, err))
		return
	}
	if _, err := queue.ReconcileOrphanedParents(ctx, p.Pool, table); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Worker %s failed to reconcile orphaned parents in schema %s: %v", p.WorkerID, table, err))
	}
	slog.InfoContext(ctx, fmt.Sprintf("Worker %s recovered %d stale tasks from previous run", p.WorkerID, n+m))
}

// Shutdown waits up to timeout for the running tasks, cancels the rest, and hands every row this
// worker still holds back to pending.
func (p *Poller) Shutdown(timeout time.Duration) {
	if p.cancelTask == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		p.tasks.Wait()
		close(done)
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		slog.Warn(fmt.Sprintf("Worker %s shutdown timeout after %s, cancelling remaining tasks", p.WorkerID, timeout))
		p.cancelTask()
		<-done
	}
	p.recovery.Wait()
	p.mu.Lock()
	claimed := p.claimed
	p.mu.Unlock()
	if !claimed {
		return
	}
	n, err := queue.ReclaimOwnProcessingTasks(context.Background(), p.Pool, p.table(), p.WorkerID, recoveryMaxRetries, nil)
	if err != nil {
		slog.Warn(fmt.Sprintf("Worker %s failed to release tasks: %v", p.WorkerID, err))
	} else if n > 0 {
		slog.Warn(fmt.Sprintf("Worker %s returned %d in-flight operations to 'pending'", p.WorkerID, n))
	}
}

func (p *Poller) reservedTotal() int {
	n := 0
	for _, r := range p.Reservations {
		n += r.Limit
	}
	return n
}

func (p *Poller) sharedPool() int { return max(0, p.MaxSlots-p.reservedTotal()) }

func (p *Poller) available() ([]queue.Reservation, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return AvailableSlots(p.MaxSlots, p.Reservations, p.inFlight, p.byType)
}

func (p *Poller) claimBatch(ctx context.Context) ([]*Task, error) {
	reserved, shared := p.available()
	if !hasCapacity(reserved, shared) {
		return nil, nil
	}
	c, err := p.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	active, err := p.scanActive(ctx, c.Conn)
	if err != nil || !active {
		return nil, err
	}
	positive := func(f func(int) int) []queue.Reservation {
		var out []queue.Reservation
		for _, r := range reserved {
			if r.Limit > 0 {
				out = append(out, queue.Reservation{Type: r.Type, Limit: f(r.Limit)})
			}
		}
		return out
	}
	account := func(tasks []*Task) {
		types := make([]string, len(tasks))
		for i, t := range tasks {
			types[i] = t.OperationType
		}
		shared = AccountTasks(reserved, shared, types)
	}
	tasks := p.claimForSchema(ctx, c.Conn, positive(func(n int) int { return min(1, n) }), min(1, max(0, shared)))
	account(tasks)
	if len(tasks) > 0 && hasCapacity(reserved, shared) {
		more := p.claimForSchema(ctx, c.Conn, positive(func(n int) int { return n }), shared)
		account(more)
		tasks = append(tasks, more...)
	}
	return tasks, nil
}

func hasCapacity(reserved []queue.Reservation, shared int) bool {
	for _, r := range reserved {
		if r.Limit > 0 {
			return true
		}
	}
	return shared > 0
}

func (p *Poller) scanActive(ctx context.Context, c *tx.Conn) (bool, error) {
	if p.routine == nil {
		var installed bool
		if err := c.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_proc p "+
			"JOIN pg_namespace n ON p.pronamespace = n.oid "+
			"WHERE n.nspname = $1 AND p.proname = $2)", "public", "schemas_with_pending_work").Scan(&installed); err != nil {
			return false, err
		}
		p.routine = &installed
	}
	if *p.routine {
		rows, err := c.Query(ctx, "SELECT * FROM public.schemas_with_pending_work()")
		if err != nil {
			return false, err
		}
		defer rows.Close()
		found := false
		for rows.Next() {
			var s *string
			if err := rows.Scan(&s); err != nil {
				return false, err
			}
			name := ""
			if s != nil && *s != "public" {
				name = *s
			}
			found = found || name == p.Schema
		}
		return found, rows.Err()
	}
	var has bool
	err := c.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM "+p.table()+" "+
		"WHERE status = 'pending' AND task_payload IS NOT NULL LIMIT 1)").Scan(&has)
	return err == nil && has, nil
}

func (p *Poller) claimForSchema(ctx context.Context, c *tx.Conn, reserved []queue.Reservation, shared int) []*Task {
	table := p.table()
	var out []*Task
	err := c.Transaction(ctx, func(ctx context.Context) error {
		claimed, err := queue.ClaimTasks(ctx, c, table, p.WorkerID, reserved, shared, p.bankCursor, p.Priority, p.Allow)
		if err != nil {
			return err
		}
		p.bankCursor = claimed.NextBankCursor
		if len(claimed.Rows) > 0 {
			p.mu.Lock()
			p.claimed = true
			p.mu.Unlock()
		}
		for _, row := range claimed.Rows {
			t, err := p.hydrate(row)
			if err != nil {
				return err
			}
			t.Folded = p.foldPeers(ctx, c, table, row, t)
			out = append(out, t)
		}
		return nil
	})
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Worker %s failed to claim tasks for schema %q: %v", p.WorkerID, p.Schema, err))
		return nil
	}
	return out
}

func parsePayload(text string) (*pyjson.OrderedMap, error) {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return nil, err
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, fmt.Errorf("TypeError: task payload is a %T, not an object", v)
	}
	return m, nil
}

func (p *Poller) hydrate(row queue.Row) (*Task, error) {
	payload, err := parsePayload(row.TaskPayload)
	if err != nil {
		return nil, err
	}
	id := row.OperationID.String()
	payload.Set("_retry_count", int64(row.RetryCount))
	payload.Set("_operation_id", id)
	payload.Set("bank_id", row.BankID)
	payload.Set("operation_id", id)
	if row.OperationType != "" {
		payload.Set("operation_type", row.OperationType)
	}
	return &Task{OperationID: id, OperationType: row.OperationType, BankID: row.BankID, Schema: p.Schema,
		RetryCount: row.RetryCount, Payload: payload}, nil
}

func optString(m *pyjson.OrderedMap, key string) *string {
	if v, ok := m.Get(key); ok {
		if s, ok := v.(string); ok {
			return &s
		}
	}
	return nil
}

func foldMember(id string, payload *pyjson.OrderedMap) (fold.Member, error) {
	m := fold.Member{OperationID: id, TenantID: optString(payload, "_tenant_id"), APIKeyID: optString(payload, "_api_key_id"),
		Strategy: optString(payload, "strategy"), Contents: []*pyjson.OrderedMap{}}
	if v, ok := payload.Get("contents"); ok {
		items, ok := v.([]any)
		if !ok {
			return m, fmt.Errorf("contents of %s is a %T", id, v)
		}
		for _, it := range items {
			om, ok := it.(*pyjson.OrderedMap)
			if !ok {
				return m, fmt.Errorf("a content item of %s is a %T", id, it)
			}
			m.Contents = append(m.Contents, om)
		}
	}
	if v, ok := payload.Get("document_tags"); ok && v != nil {
		tags, ok := v.([]any)
		if !ok {
			return m, fmt.Errorf("document_tags of %s is a %T", id, v)
		}
		m.DocumentTags = []string{}
		for _, t := range tags {
			s, _ := t.(string)
			m.DocumentTags = append(m.DocumentTags, s)
		}
	}
	if v, ok := payload.Get("_file_metadata"); ok && v != nil {
		m.HasFileMetadata = true
	}
	return m, nil
}

// foldPeers claims, in the claim transaction, the retains of the same document queued behind a
// claimed retain and merges their contents into its payload. On any failure the task runs alone.
func (p *Poller) foldPeers(ctx context.Context, c *tx.Conn, table string, row queue.Row, t *Task) []string {
	if row.SerializationKey == nil || *row.SerializationKey == "" || row.OperationType != "retain" {
		return nil
	}
	maxPeers := fold.MaxFoldPeersForRetry(row.RetryCount, fold.DefaultMaxFoldPeers)
	if maxPeers <= 0 {
		return nil
	}
	folded, err := p.fold(ctx, c, table, row, t, maxPeers)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Retain fold for document %s failed — running operation %s on its own: %v",
			*row.SerializationKey, t.OperationID, err))
		return nil
	}
	return folded
}

func (p *Poller) fold(ctx context.Context, c *tx.Conn, table string, row queue.Row, t *Task, maxPeers int) ([]string, error) {
	peerRows, err := queue.FetchFoldableRetainPeers(ctx, c, table, row.BankID, *row.SerializationKey, maxPeers)
	if err != nil || len(peerRows) == 0 {
		return nil, err
	}
	primaryPayload, err := parsePayload(row.TaskPayload)
	if err != nil {
		return nil, err
	}
	primary, err := foldMember(t.OperationID, primaryPayload)
	if err != nil {
		return nil, err
	}
	peers := make([]fold.Member, len(peerRows))
	for i, pr := range peerRows {
		payload, err := parsePayload(pr.TaskPayload)
		if err != nil {
			return nil, err
		}
		if peers[i], err = foldMember(pr.OperationID.String(), payload); err != nil {
			return nil, err
		}
	}
	plan := fold.PlanRetainFold(primary, peers, maxPeers, p.TokenBudget, p.CountTokens)
	peerIDs := plan.PeerIDs()
	if len(peerIDs) == 0 {
		return nil, nil
	}
	in := map[string]bool{}
	for _, id := range peerIDs {
		in[id] = true
	}
	var claim []uuid.UUID
	for _, pr := range peerRows {
		if in[pr.OperationID.String()] {
			claim = append(claim, pr.OperationID)
		}
	}
	merged := fold.MergeFoldContents(plan.Members)
	refs := make([]any, len(plan.Members))
	for i, m := range plan.Members {
		refs[i] = fold.MemberRef{OperationID: m.OperationID, ItemsCount: len(m.Contents)}.ToPayload()
	}
	if err := queue.MarkOperationsProcessing(ctx, c, table, p.WorkerID, claim); err != nil {
		return nil, err
	}
	contents := make([]any, len(merged))
	for i, m := range merged {
		contents[i] = m
	}
	t.Payload.Set("contents", contents)
	t.Payload.Set("_fold_members", refs)
	slog.InfoContext(ctx, fmt.Sprintf("Folded %d queued retain(s) for document %s into operation %s", len(peerIDs), *row.SerializationKey, t.OperationID))
	return peerIDs, nil
}

func (p *Poller) start(t *Task) {
	opType := t.OperationType
	if opType == "" {
		opType = "unknown"
	}
	p.mu.Lock()
	p.inFlight++
	p.byType[opType]++
	p.mu.Unlock()
	p.tasks.Add(1)
	go func() {
		defer p.tasks.Done()
		defer func() {
			p.mu.Lock()
			p.inFlight--
			if p.byType[opType]--; p.byType[opType] <= 0 {
				delete(p.byType, opType)
			}
			p.mu.Unlock()
			select {
			case p.slotFreed <- struct{}{}:
			default:
			}
		}()
		p.run(p.taskCtx, t)
	}()
}

// FormatTaskError is the stored error of a failed task: "<Class>: message", or the class alone.
func FormatTaskError(err error) string { return pyerrors.FormatTaskError(err) }

func (p *Poller) deferCount(ctx context.Context, t *Task) func(string) int {
	return func(key string) int {
		n, err := queue.DeferCount(ctx, p.Pool, p.table(), t.OperationID, key)
		if err != nil {
			slog.DebugContext(ctx, fmt.Sprintf("Could not read defer count for %s: %v", t.OperationID, err))
			return 0
		}
		return n
	}
}

// notifyWallTimeout runs OnWallTimeout; it is never fatal to the poller.
func (p *Poller) notifyWallTimeout(ctx context.Context, t *Task, msg, stageName string) {
	if p.OnWallTimeout == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Wall-timeout notification failed for task %s: %v", t.OperationID, r))
		}
	}()
	p.OnWallTimeout(ctx, t, msg, stageName)
}

func (p *Poller) run(ctx context.Context, t *Task) {
	taskType := payloadString(t, "type")
	if taskType == "" {
		taskType = "unknown"
	}
	err := p.execute(ctx, t, taskType, stage.NewHolder("executor."+taskType))
	uniform := p.Uniform
	if uniform == nil {
		uniform = DefaultUniform
	}
	rows := p.rows
	if rows == nil {
		rows = queueRows{p}
	}
	c := Classifier{Now: p.Clock.Now().UTC(), BackpressureDefer: p.BackpressureDefer, Uniform: uniform,
		DeferCount: p.deferCount(ctx, t)}
	a := c.Classify(ctx, taskType, err)
	switch a.Kind {
	case ActionNone:
		return
	case ActionCompleted:
		p.writeTerminal(ctx, t, "completed", func(id string) error { return rows.completed(ctx, id) })
	case ActionDefer:
		write := func(id string) error { return rows.deferred(ctx, id, a.At, a.Message, a.Metadata) }
		if a.Direct {
			for _, id := range t.AllOperationIDs() {
				if err := write(id); err != nil {
					slog.ErrorContext(ctx, fmt.Sprintf("Could not defer task %s: %s", t.OperationID, FormatTaskError(err)))
					return
				}
			}
			return
		}
		p.writeTerminal(ctx, t, "deferred", write)
	case ActionRetry:
		p.writeTerminal(ctx, t, "retry", func(id string) error { return rows.retry(ctx, id, a.At, a.Message) })
	case ActionFailed:
		var wt *WallTimeoutError
		if errors.As(err, &wt) {
			slog.ErrorContext(ctx, fmt.Sprintf("Task %s timed out: %s", t.OperationID, a.Message))
		} else {
			slog.ErrorContext(ctx, fmt.Sprintf("Task %s failed: %s", t.OperationID, a.Message))
		}
		p.writeTerminal(ctx, t, "failed", func(id string) error { return rows.failed(ctx, id, a.Message) })
		if a.NotifyStage != "" {
			p.notifyWallTimeout(ctx, t, a.Message, a.NotifyStage)
		}
	}
}

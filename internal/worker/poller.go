package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/retain/fold"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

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
	// Schemas, when set, are the tenants' schemas, polled in turn instead of Schema.
	Schemas func() []string
	Execute func(ctx context.Context, t *Task) error
	// Allow narrows the claim; nil claims every operation.
	Allow *queue.Allow
	// Uniform draws the jitter of deferrals; nil draws from math/rand.
	Uniform           Uniform
	BackpressureDefer time.Duration
	// OnWallTimeout tells the engine about a task the worker failed without it seeing the error.
	OnWallTimeout func(ctx context.Context, t *Task, message, stage string)
	// Config supplies the wall-clock ceilings of the task types; nil runs every task unbounded.
	Config *config.StaticConfig

	mu           sync.Mutex
	inFlight     int
	byType       map[string]int
	slotFreed    chan struct{}
	bankCursor   map[string]string // by schema
	nextSchema   int
	lastPoll     time.Time
	active       []activeTask
	lastProgress time.Time
	routine      *bool
	claimed      map[string]bool // the schemas this process claimed in
	tasks        sync.WaitGroup
	recovery     sync.WaitGroup
	taskCtx      context.Context
	cancelTask   context.CancelFunc
	life         lifecycle

	monoNow     func() time.Time
	sleep       func(ctx context.Context, d time.Duration)
	exitProcess func()
	selfExit    atomic.Bool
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

type queueRows struct {
	p      *Poller
	schema string
}

func (q queueRows) completed(ctx context.Context, id string) error {
	return queue.MarkCompleted(ctx, q.p.Pool, table(q.schema), id)
}

func (q queueRows) failed(ctx context.Context, id, msg string) error {
	return queue.MarkFailed(ctx, q.p.Pool, table(q.schema), id, msg)
}

func (q queueRows) retry(ctx context.Context, id string, at time.Time, msg string) error {
	return queue.ScheduleRetry(ctx, q.p.Pool, table(q.schema), id, at, msg)
}

func (q queueRows) deferred(ctx context.Context, id string, at time.Time, msg string, metadata *pyjson.OrderedMap) error {
	return queue.Defer(ctx, q.p.Pool, table(q.schema), id, at, msg, metadata)
}

// New is the worker of e's schema; exec runs a claimed task.
func New(e *engine.Engine, workerID string, exec func(ctx context.Context, t *Task) error) (*Poller, error) {
	s := &e.Config.Static
	enc, err := tokenizer.Get(s.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	var res []queue.Reservation
	for _, t := range config.WorkerSlotTypes() {
		if n := s.WorkerSlotReservations[t]; n > 0 {
			res = append(res, queue.Reservation{Type: t, Limit: n})
		}
	}
	return &Poller{Pool: e.Pool, Clock: e.Clock, WorkerID: workerID, Schemas: func() []string { return pollSchemas(e.Tenants()) },
		PollInterval: time.Duration(s.WorkerPollIntervalMs) * time.Millisecond, MaxSlots: s.WorkerMaxSlots,
		Reservations: res, Priority: s.WorkerConsolidationBankPriority, TokenBudget: s.RetainBatchTokens,
		CountTokens: enc.Count, Execute: exec, BackpressureDefer: time.Duration(s.BackpressureDeferSeconds) * time.Second,
		Config: s}, nil
}

func table(schema string) string { return fq.TableExplicit("async_operations", schema) }

// schemas are those to poll, "" for public.
func (p *Poller) schemas() []string {
	if p.Schemas != nil {
		return p.Schemas()
	}
	return []string{p.Schema}
}

// Run reads the database clock, recovers this worker's stale rows in the background and polls
// until ctx is done or BeginShutdown; either also stops the recovery. Tasks keep running after
// that; Shutdown drains them.
func (p *Poller) Run(parent context.Context) error {
	p.byType = map[string]int{}
	p.slotFreed = make(chan struct{}, 1)
	p.taskCtx, p.cancelTask = context.WithCancel(context.WithoutCancel(parent))
	ctx, stop := p.loopContext(parent)
	defer stop()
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
		p.mu.Lock()
		p.lastPoll = clock.MonoNow()
		p.mu.Unlock()
		if len(tasks) > 0 {
			slog.InfoContext(ctx, fmt.Sprintf("Worker %s claimed %d tasks", p.WorkerID, len(tasks)))
			for _, t := range tasks {
				p.start(t)
			}
			continue
		}
		wait(ctx, p.slotFreed, p.PollInterval)
		p.logProgressIfDue(ctx)
	}
	slog.Info(fmt.Sprintf("Worker %s polling loop stopped", p.WorkerID))
	return nil
}

// SecondsSinceLastPoll is the age of the last completed claim cycle rounded to 0.1 s; ok is
// false before the first one.
func (p *Poller) SecondsSinceLastPoll() (seconds float64, ok bool) {
	p.mu.Lock()
	last := p.lastPoll
	p.mu.Unlock()
	if last.IsZero() {
		return 0, false
	}
	s := clock.Since(last).Seconds()
	if r, err := pyfmt.RoundDigits(s, 1); err == nil {
		s = r
	}
	return s, true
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

func pollSchemas(tenants []apikey.Tenant) []string {
	out := make([]string, len(tenants))
	for i, t := range tenants {
		if t.Schema != "public" {
			out[i] = t.Schema
		}
	}
	return out
}

// claimBatch goes round the schemas with work: first one task per pool from each, then the rest from those that had
// one. The next call starts after the last schema served.
func (p *Poller) claimBatch(ctx context.Context) ([]*Task, error) {
	reserved, shared := p.available()
	if !hasCapacity(reserved, shared) {
		return nil, nil
	}
	schemas := p.schemas()
	if len(schemas) == 0 {
		return nil, nil
	}
	c, err := p.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	active, err := p.scanActive(ctx, c.Conn, schemas)
	if err != nil {
		return nil, err
	}
	start := p.nextSchema % len(schemas)
	p.nextSchema = (start + 1) % len(schemas)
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
	var tasks []*Task
	var served []int
	claim := func(i int, limit func(int) int) bool {
		got := p.claimForSchema(ctx, c.Conn, schemas[i], positive(limit), limit(max(0, shared)))
		account(got)
		tasks = append(tasks, got...)
		if len(got) > 0 {
			p.nextSchema = (i + 1) % len(schemas)
		}
		return len(got) > 0
	}
	for n := range schemas {
		i := (start + n) % len(schemas)
		if active[schemas[i]] && hasCapacity(reserved, shared) && claim(i, func(n int) int { return min(1, n) }) {
			served = append(served, i)
		}
	}
	for _, i := range served {
		if hasCapacity(reserved, shared) {
			claim(i, func(n int) int { return n })
		}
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

// scanActive are the schemas with pending work.
func (p *Poller) scanActive(ctx context.Context, c *tx.Conn, schemas []string) (map[string]bool, error) {
	active := map[string]bool{}
	if p.routine == nil {
		var installed bool
		if err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_proc p "+
			"JOIN pg_namespace n ON p.pronamespace = n.oid "+
			"WHERE n.nspname = $1 AND p.proname = $2)", "public", "schemas_with_pending_work").Scan(&installed); err != nil {
			return nil, err
		}
		p.routine = &installed
	}
	if *p.routine {
		rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, "SELECT * FROM public.schemas_with_pending_work()")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var s *string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			name := ""
			if s != nil && *s != "public" {
				name = *s
			}
			active[name] = true
		}
		return active, rows.Err()
	}
	for chunk := range slices.Chunk(schemas, schemasPerScan) {
		if len(chunk) == 1 || !scanTogether(ctx, c, chunk, active) {
			scanOneByOne(ctx, c, chunk, active)
		}
	}
	return active, nil
}

const schemasPerScan = 50

// scanTogether is scanOneByOne in one statement; false when it failed, as it does for all when one schema is missing.
func scanTogether(ctx context.Context, c *tx.Conn, schemas []string, active map[string]bool) bool {
	var sql strings.Builder
	for i, schema := range schemas {
		if i > 0 {
			sql.WriteString(" UNION ALL ")
		}
		fmt.Fprintf(&sql, "SELECT %d WHERE EXISTS(SELECT 1 FROM %s WHERE status = 'pending' AND task_payload IS NOT NULL LIMIT 1)", i, table(schema))
	}
	rows, err := c.Query(ctx, sql.String())
	if err != nil {
		return false
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return false
	}
	for _, i := range found {
		active[schemas[i]] = true
	}
	return true
}

func scanOneByOne(ctx context.Context, c *tx.Conn, schemas []string, active map[string]bool) {
	for _, schema := range schemas {
		var has bool
		if err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM "+table(schema)+" "+
			"WHERE status = 'pending' AND task_payload IS NOT NULL LIMIT 1)").Scan(&has); err == nil && has {
			active[schema] = true
		}
	}
}

func (p *Poller) claimForSchema(ctx context.Context, c *tx.Conn, schema string, reserved []queue.Reservation, shared int) []*Task {
	table := table(schema)
	var out []*Task
	err := c.Transaction(ctx, func(ctx context.Context) error {
		claimed, err := queue.ClaimTasks(ctx, c, table, p.WorkerID, reserved, shared, p.bankCursor[schema], p.Priority, p.Allow)
		if err != nil {
			return err
		}
		if p.bankCursor == nil {
			p.bankCursor = map[string]string{}
		}
		p.bankCursor[schema] = claimed.NextBankCursor
		if len(claimed.Rows) > 0 {
			p.mu.Lock()
			if p.claimed == nil {
				p.claimed = map[string]bool{}
			}
			p.claimed[schema] = true
			p.mu.Unlock()
		}
		for _, row := range claimed.Rows {
			t, err := p.hydrate(schema, row)
			if err != nil {
				return err
			}
			t.Folded = p.foldPeers(ctx, c, table, row, t)
			out = append(out, t)
		}
		return nil
	})
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Worker %s failed to claim tasks for schema %q: %v", p.WorkerID, schema, err))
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

func (p *Poller) hydrate(schema string, row queue.Row) (*Task, error) {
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
	return &Task{OperationID: id, OperationType: row.OperationType, BankID: row.BankID, Schema: schema,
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
	p.addActive(t, opType)
	p.tasks.Add(1)
	go func() {
		defer p.tasks.Done()
		defer p.removeActive(t.OperationID)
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
		n, err := queue.DeferCount(ctx, p.Pool, table(t.Schema), t.OperationID, key)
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

// operationLabel is the operation label of a task's metrics: every retain type counts as retain.
func operationLabel(t *Task, taskType string) string {
	op := payloadString(t, "operation_type")
	if op == "" {
		op = taskType
	}
	switch op {
	case "batch_retain", "file_convert_retain":
		return "retain"
	}
	return op
}

func (p *Poller) run(ctx context.Context, t *Task) {
	ctx = llm.MarkBackground(ctx)
	taskType := payloadString(t, "type")
	if taskType == "" {
		taskType = "unknown"
	}
	started := clock.MonoNow()
	record := func(outcome metrics.Outcome) {
		bankID := payloadString(t, "bank_id")
		if bankID == "" {
			bankID = "unknown"
		}
		metrics.Default().RecordOperation(ctx, metrics.Operation{Name: operationLabel(t, taskType), Source: "worker",
			BankID: bankID, Duration: clock.Since(started), Outcome: outcome})
	}
	err := p.execute(ctx, t, taskType, stage.NewHolder("executor."+taskType))
	uniform := p.Uniform
	if uniform == nil {
		uniform = DefaultUniform
	}
	rows := p.rows
	if rows == nil {
		rows = queueRows{p, t.Schema}
	}
	c := Classifier{Now: p.Clock.Now().UTC(), BackpressureDefer: p.BackpressureDefer, Uniform: uniform,
		DeferCount: p.deferCount(ctx, t)}
	a := c.Classify(ctx, taskType, err)
	switch a.Kind {
	case ActionNone:
		return
	case ActionCompleted:
		if p.writeTerminal(ctx, t, "completed", func(id string) error { return rows.completed(ctx, id) }) {
			record(metrics.Success)
		}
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
		record(metrics.Failure)
		if a.NotifyStage != "" {
			p.notifyWallTimeout(ctx, t, a.Message, a.NotifyStage)
		}
	}
}

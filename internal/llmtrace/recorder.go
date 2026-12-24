package llmtrace

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

const insertColumns = `
    (id, bank_id, operation, scope, trace_id, span_id, parent_span_id,
     provider, model, status,
     started_at, ended_at, duration_ms,
     input_tokens, output_tokens, cached_tokens, thoughts_tokens, total_tokens,
     input, output, error, llm_info, metadata)
VALUES
    ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
     $11, $12, $13, $14, $15, $16, $17, $18,
     $19::jsonb, $20::jsonb, $21, $22::jsonb, $23::jsonb)
`

const (
	shutdownDrain   = 5 * time.Second
	rowsWrittenMax  = 4096
	defaultMaxRows  = 500
	defaultInterval = 500 * time.Millisecond
)

// LockedInIDOrder is the target CTE that locks the llm_requests rows matching where by id, the
// one lock order every multi-row writer of the table shares.
func LockedInIDOrder(table, where string) string {
	return fmt.Sprintf("WITH target AS MATERIALIZED (SELECT id FROM %s WHERE %s ORDER BY id FOR UPDATE)", table, where)
}

type record struct {
	provider, model, scope, status string
	startedAt, endedAt             time.Time
	durationMs                     int64
	bankID, operation              *string
	traceID, spanID, parentSpanID  *string
	input, output                  any
	err                            *string
	inputTokens, outputTokens      *int64
	cachedTokens, thoughtsTokens   *int64
	totalTokens                    *int64
	llmInfo, metadata              *pyjson.OrderedMap
}

type bufferedRow struct {
	schema string
	rec    *record
}

// Recorder writes every traced model call to llm_requests of the tenant schema it was made in.
// Rows are buffered and written in batches: at MaxRows rows, or FlushInterval after the first
// row of a batch. A crash loses the buffered rows; writes never fail the traced call.
type Recorder struct {
	// Pool is the pool to write through; nil while the database is not up.
	Pool  func() *pool.Pool
	Names fq.Names
	Clock clock.Clock
	// IDs mints span and row ids; nil means ids.Default.
	IDs           *ids.Generator
	FlushInterval time.Duration
	MaxRows       int

	enabled bool
	oracle  bool
	// metadataOnly (LLM_TRACE_DETAIL=metadata) keeps no prompt, reply, request details, tool names or error text.
	metadataOnly bool
	allowed      []string
	excluded     []string
	maxChars     int

	mu             sync.Mutex
	buffer         []bufferedRow
	flushScheduled bool
	stopTimer      chan struct{}
	writes         pendingWrites
	memoryIDWrites pendingWrites
	written        map[string]*list.Element
	writtenOrder   *list.List
}

// NewRecorder reads the LLM_TRACE_* settings.
func NewRecorder(s *config.StaticConfig, p func() *pool.Pool, names fq.Names, clk clock.Clock) *Recorder {
	return &Recorder{
		Pool: p, Names: names, Clock: clk, FlushInterval: defaultInterval, MaxRows: defaultMaxRows,
		enabled: s.LLMTraceEnabled, oracle: s.DatabaseBackend == "oracle", metadataOnly: s.LLMTraceDetail == "metadata",
		allowed: s.LLMTraceScopes, excluded: s.LLMTraceExcludeScopes, maxChars: s.LLMTraceMaxChars,
		written: map[string]*list.Element{}, writtenOrder: list.New(),
	}
}

func (r *Recorder) newUUID() uuid.UUID {
	if r.IDs != nil {
		return r.IDs.NewUUID()
	}
	return ids.NewUUID()
}

// ScopeMatches reports whether scope is one of patterns; a pattern ending in "*" matches a prefix.
func ScopeMatches(scope string, patterns []string) bool {
	for _, p := range patterns {
		if pre, ok := strings.CutSuffix(p, "*"); ok {
			if strings.HasPrefix(scope, pre) {
				return true
			}
		} else if scope == p {
			return true
		}
	}
	return false
}

// IsEnabled reports whether calls of scope are traced.
func (r *Recorder) IsEnabled(scope string) bool {
	if !r.enabled || r.oracle || ScopeMatches(scope, r.excluded) {
		return false
	}
	if len(r.allowed) > 0 {
		return ScopeMatches(scope, r.allowed)
	}
	return true
}

// RecordLLMCall buffers the row of a chat call.
func (r *Recorder) RecordLLMCall(ctx context.Context, c llm.CallRecord) {
	r.record(ctx, c, nil, nil)
}

// RecordModelCall buffers the row of an embedding or rerank call.
func (r *Recorder) RecordModelCall(ctx context.Context, c llm.ModelCallRecord) {
	n := c.InputCount
	input := c.StructuredInput
	if input == nil {
		input = []any{}
	}
	r.record(ctx, c.CallRecord, &n, input)
}

// RecordDecisionCall buffers the row of a request to the decision model.
func (r *Recorder) RecordDecisionCall(ctx context.Context, c llm.CallRecord, request any) {
	r.record(ctx, c, nil, request)
}

func nonZero(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// micros is timedelta(seconds=d) in microseconds, d taken as float seconds: whole seconds and
// whole microseconds of the fraction, then the remainder rounded half to an even total.
func micros(d time.Duration) int64 {
	secs := max(float64(d)/1e9, 0)
	whole, frac := math.Modf(secs)
	wholeUs, rest := math.Modf(float64(frac * 1e6))
	x := int64(whole)*1_000_000 + int64(wholeUs)
	w := math.Round(rest)
	if math.Abs(w-rest) == 0.5 {
		odd := float64(x & 1)
		w = 2*math.Round((rest+odd)*0.5) - odd
	}
	return x + int64(w)
}

// ErrorText is "<Python class>: <message>" of the outermost link that names a class.
func ErrorText(err error) string {
	var c llm.PyClasser
	if errors.As(err, &c) {
		if e, ok := c.(error); ok {
			return c.PyClass() + ": " + e.Error()
		}
	}
	return "Exception: " + err.Error()
}

// errorClass is the Python class ErrorText names.
func errorClass(err error) string {
	var c llm.PyClasser
	if errors.As(err, &c) {
		if _, ok := c.(error); ok {
			return c.PyClass()
		}
	}
	return "Exception"
}

func (r *Recorder) record(ctx context.Context, c llm.CallRecord, inputCount *int, structured any) {
	recordSpan(ctx, c)
	if !r.IsEnabled(c.Scope) {
		return
	}
	tc := llm.TraceContextFrom(ctx)
	ended := r.Clock.Now().UTC().Truncate(time.Microsecond)
	started := ended.Add(-time.Duration(micros(c.Duration)) * time.Microsecond)

	metadata := pyjson.NewOrderedMap()
	if tc != nil && tc.Metadata != nil {
		for k, v := range tc.Metadata.All() {
			metadata.Set(k, v)
		}
	}
	if cm := llm.CallMetadataFrom(ctx); cm != nil {
		for k, v := range cm.All() {
			metadata.Set(k, v)
		}
	}
	if op := llm.BackgroundOperationFrom(ctx); op != "" {
		metadata.Set("operation_id", op)
	}
	if id := tracing.TraceID(ctx); id != "" {
		metadata.Set("otel_trace_id", id)
	}
	info := pyjson.NewOrderedMap()
	if req := llm.RequestParamsFrom(ctx); req != nil && req.Len() > 0 && !r.metadataOnly {
		info.Set("request", req)
	}
	if c.FinishReason != "" {
		info.Set("finish_reason", c.FinishReason)
	}
	if len(c.ToolCalls) > 0 && !r.metadataOnly {
		names := make([]any, len(c.ToolCalls))
		for i, t := range c.ToolCalls {
			names[i] = t.Name
		}
		info.Set("tool_calls", names)
	}
	if inputCount != nil {
		info.Set("input_count", int64(*inputCount))
	}

	rec := &record{
		provider: c.Provider, model: c.Model, scope: c.Scope, status: "success",
		startedAt: started, endedAt: ended,
		durationMs:   int64(float64(micros(c.Duration)) / 1e6 * 1000),
		inputTokens:  nonZero(c.Usage.InputTokens),
		outputTokens: nonZero(c.Usage.OutputTokens), cachedTokens: nonZero(c.Usage.CachedTokens),
		thoughtsTokens: nonZero(c.Usage.ThoughtsTokens),
		totalTokens:    nonZero(c.Usage.InputTokens + c.Usage.OutputTokens),
		llmInfo:        info, metadata: metadata,
	}
	if tc != nil {
		if tc.BankID != nil && *tc.BankID != "" {
			rec.bankID = tc.BankID
		}
		rec.operation = tc.Operation
		rec.traceID = optString(tc.TraceID)
		rec.parentSpanID = optString(tc.OperationSpanID)
	}
	if rec.bankID == nil {
		rec.bankID = llm.BankIDFrom(ctx)
	}
	span := r.newUUID().String()
	rec.spanID = &span
	if c.Err != nil {
		rec.status = "error"
		e := errorClass(c.Err)
		if !r.metadataOnly {
			e = ErrorText(c.Err)
		}
		rec.err = &e
	}
	if !r.metadataOnly {
		if structured != nil {
			rec.input = structured
		} else {
			rec.input = messagesValue(c.Messages)
		}
		if c.Err == nil {
			rec.output = c.ResponseContent
		}
	}
	r.buffer1(r.Names.Schema(ctx), rec)
}

func messagesValue(msgs []llm.Message) []any {
	out := make([]any, len(msgs))
	for i, m := range msgs {
		o := pyjson.NewOrderedMap()
		o.Set("role", m.Role)
		o.Set("content", m.ContentValue())
		out[i] = o
	}
	return out
}

func (r *Recorder) buffer1(schema string, rec *record) {
	r.mu.Lock()
	r.buffer = append(r.buffer, bufferedRow{schema, rec})
	if len(r.buffer) >= r.MaxRows {
		r.writeBuffered()
	} else if !r.flushScheduled {
		r.flushScheduled = true
		stop := make(chan struct{})
		r.stopTimer = stop
		interval := r.FlushInterval
		r.writes.schedule(func() { r.flushLater(interval, stop) })
	}
	if rec.traceID != nil {
		r.markWritten(*rec.traceID)
	}
	r.mu.Unlock()
}

// writeBuffered starts the write of the buffer; r.mu is held, so a Flush that finds the buffer
// empty also finds the pending write.
func (r *Recorder) writeBuffered() {
	if batch := r.take(); len(batch) > 0 {
		r.writes.schedule(func() { r.writeBatch(batch) })
	}
}

func (r *Recorder) take() []bufferedRow {
	batch := r.buffer
	r.buffer = nil
	return batch
}

// flushLater is a pending write itself, so Flush (and the memory-id patch after it) waits for it.
func (r *Recorder) flushLater(interval time.Duration, stop chan struct{}) {
	t := time.NewTimer(interval)
	select {
	case <-t.C:
	case <-stop:
		t.Stop()
		return
	}
	r.mu.Lock()
	r.flushScheduled = false
	batch := r.take()
	r.mu.Unlock()
	if len(batch) > 0 {
		r.writeBatch(batch)
	}
}

func (r *Recorder) markWritten(traceID string) {
	if e, ok := r.written[traceID]; ok {
		r.writtenOrder.MoveToBack(e)
		return
	}
	r.written[traceID] = r.writtenOrder.PushBack(traceID)
	for r.writtenOrder.Len() > rowsWrittenMax {
		oldest := r.writtenOrder.Front()
		r.writtenOrder.Remove(oldest)
		delete(r.written, oldest.Value.(string))
	}
}

// Flush writes every buffered row now and waits for the pending writes, an armed flush timer
// included (up to FlushInterval).
func (r *Recorder) Flush() {
	r.mu.Lock()
	r.writeBuffered()
	r.mu.Unlock()
	r.writes.drain()
}

// FlushOnShutdown writes what is buffered and waits for every pending write, at most 5 s; call
// it before the pool closes.
func (r *Recorder) FlushOnShutdown() {
	r.mu.Lock()
	if r.stopTimer != nil && r.flushScheduled {
		close(r.stopTimer)
	}
	r.stopTimer = nil
	r.flushScheduled = false
	r.writeBuffered()
	r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		r.writes.drain()
		r.memoryIDWrites.drain()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownDrain):
		slog.Warn(fmt.Sprintf("LLM trace write(s) still in flight after %gs", shutdownDrain.Seconds()))
	}
}

// SafeJSON is v as json.dumps text, or a {"_truncated": true, ...} marker with a preview when it
// is longer than maxChars (0: no limit); nil for nil.
func SafeJSON(v any, maxChars int) *string {
	if v == nil {
		return nil
	}
	s, err := pyjson.Dumps(traceValue(v), pyjson.Options{EnsureASCII: true})
	if err != nil {
		slog.Debug("Failed to serialize llm trace data", "error", err)
		return nil
	}
	if maxChars > 0 && len(s) > maxChars {
		m := pyjson.NewOrderedMap()
		m.Set("_truncated", true)
		m.Set("_original_chars", int64(len(s)))
		m.Set("preview", s[:maxChars])
		s, _ = pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
	}
	return &s
}

func traceValue(v any) any {
	switch x := v.(type) {
	case time.Time:
		return pyfmt.Isoformat(x)
	case uuid.UUID:
		return x.String()
	case []byte:
		return "<bytes>"
	case []llm.Message:
		return messagesValue(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = traceValue(e)
		}
		return out
	case *pyjson.OrderedMap:
		if x == nil {
			return nil
		}
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, traceValue(e))
		}
		return out
	}
	return v
}

func (r *Recorder) args(rec *record, id uuid.UUID) []any {
	info, meta := "{}", "{}"
	if s := SafeJSON(rec.llmInfo, r.maxChars); s != nil {
		info = *s
	}
	if s := SafeJSON(rec.metadata, r.maxChars); s != nil {
		meta = *s
	}
	return []any{
		id, rec.bankID, rec.operation, rec.scope, rec.traceID, rec.spanID, rec.parentSpanID,
		rec.provider, rec.model, rec.status,
		rec.startedAt, rec.endedAt, rec.durationMs,
		rec.inputTokens, rec.outputTokens, rec.cachedTokens, rec.thoughtsTokens, rec.totalTokens,
		SafeJSON(rec.input, r.maxChars), SafeJSON(rec.output, r.maxChars), rec.err, info, meta,
	}
}

func (r *Recorder) acquire(ctx context.Context, p *pool.Pool) (*pool.Conn, error) {
	var c *pool.Conn
	err := pool.Retry(ctx, 1, func(ctx context.Context) error {
		var err error
		c, err = p.Acquire(ctx)
		return err
	})
	return c, err
}

func (r *Recorder) writeBatch(batch []bufferedRow) {
	p := r.pool()
	if p == nil {
		slog.Debug("LLM trace skipped: pool not available")
		return
	}
	var schemas []string
	bySchema := map[string][][]any{}
	for _, row := range batch {
		if _, ok := bySchema[row.schema]; !ok {
			schemas = append(schemas, row.schema)
		}
		bySchema[row.schema] = append(bySchema[row.schema], r.args(row.rec, r.newUUID()))
	}
	ctx := context.Background()
	c, err := r.acquire(ctx, p)
	if err != nil {
		slog.Warn(fmt.Sprintf("LLM trace write failed for %d row(s): %s", len(batch), err))
		return
	}
	defer c.Release()
	for _, schema := range schemas {
		rows := bySchema[schema]
		query := "INSERT INTO " + fq.TableExplicit("llm_requests", schema) + " " + insertColumns
		b := &pgx.Batch{}
		for _, row := range rows {
			b.Queue(query, row...)
		}
		if err := c.Raw().SendBatch(ctx, b).Close(); err != nil {
			slog.Warn(fmt.Sprintf("LLM trace batch write failed for %d row(s) in schema=%s: %s", len(rows), schema, err))
			for _, row := range rows {
				if _, err := c.Exec(ctx, query, row...); err != nil {
					slog.Warn(fmt.Sprintf("LLM trace write failed in schema=%s: %s", schema, err))
				}
			}
		}
	}
}

func (r *Recorder) pool() *pool.Pool {
	if r.Pool == nil {
		return nil
	}
	return r.Pool()
}

func dedupe(lists ...[]string) []any {
	seen := map[string]bool{}
	var out []any
	for _, l := range lists {
		for _, s := range l {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// AttachMemoryIDs patches metadata.memory_ids (created) and metadata.source_memory_ids (consumed)
// onto every row of tc's trace, in the background, once its buffered rows are written. The ids
// passed come first, then those recorded on tc; duplicates are dropped.
func (r *Recorder) AttachMemoryIDs(ctx context.Context, tc *llm.TraceContext, created, source []string) {
	if !r.enabled || r.oracle || tc == nil || tc.TraceID == "" {
		return
	}
	tcCreated, tcSource := tc.MemoryIDs()
	patch := pyjson.NewOrderedMap()
	if ids := dedupe(created, tcCreated); len(ids) > 0 {
		patch.Set("memory_ids", ids)
	}
	if ids := dedupe(source, tcSource); len(ids) > 0 {
		patch.Set("source_memory_ids", ids)
	}
	if patch.Len() == 0 {
		return
	}
	r.mu.Lock()
	_, traced := r.written[tc.TraceID]
	r.mu.Unlock()
	if !traced {
		return
	}
	schema := r.Names.Schema(ctx)
	bankID, traceID := tc.BankID, tc.TraceID
	r.memoryIDWrites.schedule(func() { r.attach(schema, bankID, traceID, patch) })
}

func (r *Recorder) attach(schema string, bankID *string, traceID string, patch *pyjson.OrderedMap) {
	r.Flush()
	p := r.pool()
	if p == nil {
		slog.Debug("LLM trace memory_id attach skipped: pool not available")
		return
	}
	ctx := context.Background()
	table := fq.TableExplicit("llm_requests", schema)
	body, _ := pyjson.Dumps(patch, pyjson.Options{EnsureASCII: true})
	c, err := r.acquire(ctx, p)
	if err == nil {
		_, err = c.Exec(ctx, LockedInIDOrder(table, "bank_id = $1 AND trace_id = $2")+" "+
			"UPDATE "+table+" t SET metadata = t.metadata || $3::jsonb FROM target WHERE t.id = target.id",
			bankID, traceID, body)
		c.Release()
	}
	if err != nil {
		slog.Warn(fmt.Sprintf("LLM trace memory_id attach failed for trace=%s: %s", traceID, err))
	}
}

type pendingWrites struct {
	mu   sync.Mutex
	next int
	set  map[int]chan struct{}
}

func (p *pendingWrites) schedule(f func()) {
	p.mu.Lock()
	if p.set == nil {
		p.set = map[int]chan struct{}{}
	}
	id := p.next
	p.next++
	done := make(chan struct{})
	p.set[id] = done
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			delete(p.set, id)
			p.mu.Unlock()
			close(done)
		}()
		f()
	}()
}

// drain waits for the writes in flight now.
func (p *pendingWrites) drain() {
	p.mu.Lock()
	chans := make([]chan struct{}, 0, len(p.set))
	for _, c := range p.set {
		chans = append(chans, c)
	}
	p.mu.Unlock()
	for _, c := range chans {
		<-c
	}
}

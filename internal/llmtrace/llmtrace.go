// Package llmtrace reads the traced LLM requests of a bank: the paged list (flat or by
// operation run) with payload previews, one request in full, and the per-bucket counts and sums.
package llmtrace

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

const metaColumns = "id, bank_id, operation, scope, trace_id, span_id, parent_span_id, " +
	"provider, model, status, started_at, ended_at, duration_ms, " +
	"input_tokens, output_tokens, cached_tokens, thoughts_tokens, total_tokens, " +
	"error, llm_info, metadata"

// PreviewBytes is how much of a call's input and output the list returns.
const PreviewBytes = 2000

// previewColumns cut input and output in SQL: a payload up to PreviewBytes comes back whole in <col>, a longer
// one only as its first bytes in <col>_head (raw bytes, so SQL_ASCII cannot split a character in SQL) and its
// size in <col>_bytes.
var previewColumns = func() string {
	preview := func(col string) string {
		size := fmt.Sprintf("octet_length(%s::text)", col)
		return fmt.Sprintf("CASE WHEN %[2]s <= %[3]d THEN %[1]s END AS %[1]s, "+
			"CASE WHEN %[2]s > %[3]d THEN substring(convert_to(%[1]s::text, 'UTF8') FROM 1 FOR %[3]d) "+
			"END AS %[1]s_head, %[2]s AS %[1]s_bytes", col, size, PreviewBytes)
	}
	return metaColumns + ", " + preview("input") + ", " + preview("output")
}()

const (
	embeddingScopePrefix = "embedding_"
	rerankScope          = "rerank"
	decisionScopePrefix  = "decision_"
)

var callTypeSQL = func() map[string]string {
	like := func(prefix string) string { return strings.ReplaceAll(prefix, "_", `\_`) }
	m := map[string]string{
		"embedding": `scope LIKE '` + like(embeddingScopePrefix) + `%' ESCAPE '\'`,
		"rerank":    `scope = '` + rerankScope + `'`,
		"decision":  `scope LIKE '` + like(decisionScopePrefix) + `%' ESCAPE '\'`,
	}
	others := strings.Join([]string{m["embedding"], m["rerank"], m["decision"]}, " OR ")
	m["llm"] = "NOT (" + strings.ReplaceAll(others, "scope", "COALESCE(scope, '')") + ")"
	return m
}()

// CallTypeClause is the SQL condition over scope selecting one kind of model call.
func CallTypeClause(callType string) (string, error) {
	if s, ok := callTypeSQL[callType]; ok {
		return s, nil
	}
	return "", &engine.ErrValue{Msg: fmt.Sprintf("call_type must be one of embedding, rerank, decision, llm, got %s", pyval.Repr(callType))}
}

// RetentionDays is how many days the maintenance sweep keeps LLM requests, or nil when it never
// deletes them.
func RetentionDays(s *config.StaticConfig) *int {
	if s.RetentionSweepIntervalSeconds > 0 && s.LLMTraceEnabled && s.LLMTraceRetentionDays > 0 {
		d := s.LLMTraceRetentionDays
		return &d
	}
	return nil
}

// Service reads llm_requests over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
}

func New(e *engine.Engine, b *banks.Service) *Service { return &Service{e: e, banks: b} }

// ListQuery filters a list. Empty strings in the equality filters and CallType mean no filter;
// DocumentID, MemoryID, OperationID and OtelTraceID filter whenever they are set.
type ListQuery struct {
	Status, Operation, Scope, CallType, Provider, TraceID string
	DocumentID, MemoryID, OperationID, OtelTraceID        *string
	StartDate, EndDate                                    *time.Time
	Group                                                 bool
	Limit                                                 int64
	Offset                                                *big.Int
}

// Entry is one llm_requests row. Input and Output are nil for NULL; LLMInfo and Metadata are the
// decoded JSON, an empty object for NULL.
type Entry struct {
	ID                                                                  string
	BankID, Operation, Scope, TraceID, SpanID, ParentSpanID, Provider   *string
	Model                                                               *string
	Status                                                              string
	StartedAt, EndedAt                                                  *string
	DurationMs, InputTokens, OutputTokens, CachedTokens, ThoughtsTokens *int64
	TotalTokens                                                         *int64
	Input, Output                                                       any
	Error                                                               *string
	LLMInfo, Metadata                                                   any
}

// List is one page of a bank's requests.
type List struct {
	Total         int64
	Items         []Entry
	RetentionDays *int
}

func (s *Service) withConn(ctx context.Context, fn func(*tx.Conn) error) error {
	c, err := s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return err
	}
	defer c.Release()
	return fn(c.Conn)
}

func (s *Service) requireBank(ctx context.Context, rc *engine.RequestContext, bankID string) (context.Context, error) {
	ctx, err := s.e.BankWide(ctx, rc, "read the bank's LLM requests", bankID, plugin.GetBankProfile)
	if err != nil {
		return ctx, err
	}
	return ctx, s.banks.RequireBankExists(ctx, bankID)
}

func int64Arg(n *big.Int, argNum int) (int64, error) {
	if n == nil || !n.IsInt64() {
		return 0, fmt.Errorf("invalid input for query argument $%d: %v (value out of int64 range)", argNum, n)
	}
	return n.Int64(), nil
}

// List is a page of the bank's requests, newest first, paged per call, or with Group per operation run (all
// calls sharing a trace_id; an untraced call is a run of its own), whole runs per page.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, bankID string, q ListQuery) (*List, error) {
	ctx, err := s.requireBank(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	where := []string{"bank_id = $1"}
	params := []any{bankID}
	idx := 2
	for _, f := range []struct{ column, value string }{
		{"status", q.Status}, {"operation", q.Operation}, {"scope", q.Scope}, {"provider", q.Provider}, {"trace_id", q.TraceID},
	} {
		if f.value != "" {
			where = append(where, fmt.Sprintf("%s = $%d", f.column, idx))
			params = append(params, f.value)
			idx++
		}
	}
	if q.CallType != "" {
		clause, err := CallTypeClause(q.CallType)
		if err != nil {
			return nil, err
		}
		where = append(where, clause)
	}
	if q.DocumentID != nil {
		where = append(where, fmt.Sprintf("metadata->>'document_id' = $%d", idx))
		params = append(params, *q.DocumentID)
		idx++
	}
	if q.OtelTraceID != nil {
		where = append(where, fmt.Sprintf("metadata->>'otel_trace_id' = $%d", idx))
		params = append(params, strings.ToLower(*q.OtelTraceID))
		idx++
	}
	if q.OperationID != nil {
		opIDs, err := s.operationAndChildren(ctx, bankID, *q.OperationID)
		if err != nil {
			return nil, err
		}
		where = append(where, fmt.Sprintf("metadata->>'operation_id' = ANY($%d::text[])", idx))
		params = append(params, opIDs)
		idx++
	}
	if q.MemoryID != nil {
		where = append(where, fmt.Sprintf("(metadata->'memory_ids' ? $%d OR metadata->'source_memory_ids' ? $%d)", idx, idx))
		params = append(params, *q.MemoryID)
		idx++
	}
	if q.StartDate != nil {
		where = append(where, fmt.Sprintf("started_at >= $%d", idx))
		params = append(params, *q.StartDate)
		idx++
	}
	if q.EndDate != nil {
		where = append(where, fmt.Sprintf("started_at < $%d", idx))
		params = append(params, *q.EndDate)
		idx++
	}
	whereSQL := strings.Join(where, " AND ")
	table := s.e.Names.Table(ctx, "llm_requests")
	out := &List{RetentionDays: RetentionDays(&s.e.Config.Static)}
	err = s.withConn(ctx, func(c *tx.Conn) error {
		var recs []pg.Record
		if q.Group {
			const runKey = "COALESCE(trace_id, 'single:' || id::text)"
			if err := c.QueryRow(ctx, fmt.Sprintf("SELECT COUNT(*) AS total FROM (SELECT 1 FROM %s WHERE %s GROUP BY %s) q", table, whereSQL, runKey),
				params...).Scan(&out.Total); err != nil {
				return err
			}
			off, err := int64Arg(q.Offset, idx+1)
			if err != nil {
				return err
			}
			rows, err := c.Query(ctx, fmt.Sprintf(`
                    SELECT %s AS run_key, MAX(started_at) AS run_end
                    FROM %s WHERE %s
                    GROUP BY %s
                    ORDER BY run_end DESC
                    LIMIT $%d OFFSET $%d
                    `, runKey, table, whereSQL, runKey, idx, idx+1), append(params, q.Limit, off)...)
			if err != nil {
				return err
			}
			keyRecs, err := pg.CollectRecords(rows)
			if err != nil {
				return err
			}
			if len(keyRecs) > 0 {
				keys := make([]string, len(keyRecs))
				for i, r := range keyRecs {
					keys[i], _ = r.Get("run_key").(string)
				}
				rows, err := c.Query(ctx, fmt.Sprintf(`
                        SELECT %s FROM %s
                        WHERE %s AND %s = ANY($%d::text[])
                        ORDER BY started_at DESC
                        `, previewColumns, table, whereSQL, runKey, idx), append(params, keys)...)
				if err != nil {
					return err
				}
				if recs, err = pg.CollectRecords(rows); err != nil {
					return err
				}
			}
		} else {
			if err := c.QueryRow(ctx, fmt.Sprintf("SELECT COUNT(*) AS total FROM %s WHERE %s", table, whereSQL), params...).Scan(&out.Total); err != nil {
				return err
			}
			off, err := int64Arg(q.Offset, idx+1)
			if err != nil {
				return err
			}
			rows, err := c.Query(ctx, fmt.Sprintf(`
                    SELECT %s FROM %s
                    WHERE %s
                    ORDER BY started_at DESC
                    LIMIT $%d OFFSET $%d
                    `, previewColumns, table, whereSQL, idx, idx+1), append(params, q.Limit, off)...)
			if err != nil {
				return err
			}
			if recs, err = pg.CollectRecords(rows); err != nil {
				return err
			}
		}
		out.Items = make([]Entry, len(recs))
		for i, r := range recs {
			if out.Items[i], err = entry(r, true); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func optStr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func optInt(v any) *int64 {
	if n, ok := v.(int64); ok {
		return &n
	}
	return nil
}

func isoStr(v any) *string {
	if s, ok := pg.Iso(v).(string); ok {
		return &s
	}
	return nil
}

// jsonValue decodes a json/jsonb column; NULL is def.
func jsonValue(v any, def func() any) (any, error) {
	if v == nil {
		return def(), nil
	}
	s, ok := v.(string)
	if !ok {
		return v, nil
	}
	return pyjson.LoadsString(s)
}

// operationAndChildren is the operation id and, for a batch retain, the ids of its sub-batches.
func (s *Service) operationAndChildren(ctx context.Context, bankID, operationID string) ([]string, error) {
	ids := []string{operationID}
	opUUID, ok := operations.ParseUUID(operationID)
	if !ok {
		return ids, nil
	}
	err := s.withConn(ctx, func(c *tx.Conn) error {
		rows, err := c.Query(ctx, fmt.Sprintf("SELECT operation_id FROM %s WHERE bank_id = $1 AND result_metadata::jsonb @> $2::jsonb",
			s.e.Names.Table(ctx, "async_operations")), bankID, `{"parent_operation_id": "`+opUUID.String()+`"}`)
		if err != nil {
			return err
		}
		recs, err := pg.CollectRecords(rows)
		if err != nil {
			return err
		}
		for _, r := range recs {
			id, _ := r.Get("operation_id").(uuid.UUID)
			ids = append(ids, id.String())
		}
		return nil
	})
	return ids, err
}

// Get is one request of the bank with its full input and output; nil when the id is not a UUID, the bank does
// not exist or the request is not the bank's.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, requestID string) (*Entry, error) {
	id, ok := operations.ParseUUID(requestID)
	if !ok {
		return nil, nil
	}
	ctx, err := s.e.BankWide(ctx, rc, "read the bank's LLM requests", bankID, plugin.GetBankProfile)
	if err != nil {
		return nil, err
	}
	if p, err := s.banks.ProfileIfExists(ctx, bankID); err != nil || p == nil {
		return nil, err
	}
	var out *Entry
	err = s.withConn(ctx, func(c *tx.Conn) error {
		rows, err := c.Query(ctx, fmt.Sprintf("SELECT %s, input, output FROM %s WHERE id = $1 AND bank_id = $2",
			metaColumns, s.e.Names.Table(ctx, "llm_requests")), id, bankID)
		if err != nil {
			return err
		}
		recs, err := pg.CollectRecords(rows)
		if err != nil || len(recs) == 0 {
			return err
		}
		e, err := entry(recs[0], false)
		out = &e
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// payload is a row's input or output: whole, or with preview the truncation marker for a long one.
func payload(r pg.Record, col string, preview bool) (any, error) {
	if !preview {
		return jsonValue(r.Get(col), func() any { return nil })
	}
	if head, ok := r.Get(col + "_head").([]byte); ok {
		m := pyjson.NewOrderedMap()
		m.Set("_truncated", true)
		m.Set("_original_bytes", r.Get(col+"_bytes"))
		m.Set("preview", strings.ToValidUTF8(string(head), ""))
		return m, nil
	}
	return jsonValue(r.Get(col), func() any { return nil })
}

func entry(r pg.Record, preview bool) (Entry, error) {
	id, _ := r.Get("id").(uuid.UUID)
	status, _ := r.Get("status").(string)
	e := Entry{
		ID: id.String(), BankID: optStr(r.Get("bank_id")), Operation: optStr(r.Get("operation")), Scope: optStr(r.Get("scope")),
		TraceID: optStr(r.Get("trace_id")), SpanID: optStr(r.Get("span_id")), ParentSpanID: optStr(r.Get("parent_span_id")),
		Provider: optStr(r.Get("provider")), Model: optStr(r.Get("model")), Status: status,
		StartedAt: isoStr(r.Get("started_at")), EndedAt: isoStr(r.Get("ended_at")), DurationMs: optInt(r.Get("duration_ms")),
		InputTokens: optInt(r.Get("input_tokens")), OutputTokens: optInt(r.Get("output_tokens")),
		CachedTokens: optInt(r.Get("cached_tokens")), ThoughtsTokens: optInt(r.Get("thoughts_tokens")),
		TotalTokens: optInt(r.Get("total_tokens")), Error: optStr(r.Get("error")),
	}
	empty := func() any { return pyjson.NewOrderedMap() }
	var err error
	if e.Input, err = payload(r, "input", preview); err != nil {
		return e, err
	}
	if e.Output, err = payload(r, "output", preview); err != nil {
		return e, err
	}
	if e.LLMInfo, err = jsonValue(r.Get("llm_info"), empty); err != nil {
		return e, err
	}
	if e.Metadata, err = jsonValue(r.Get("metadata"), empty); err != nil {
		return e, err
	}
	return e, nil
}

// TokenSums are a bucket's token totals.
type TokenSums struct{ Input, Output, Cached, Thoughts, Total int64 }

// SeriesSums are the calls, tokens (total plus reasoning), failed calls and summed duration of one series value
// in a bucket.
type SeriesSums struct{ Calls, Tokens, Errors, DurationMs int64 }

// Bucket is one time bucket. Statuses and Series keep the key order of first appearance in the
// rows; Series is nil without a split.
type Bucket struct {
	Time         string
	StatusKeys   []string
	Statuses     map[string]int64
	Total        int64
	Tokens       TokenSums
	DurationMs   int64
	SeriesKeys   []string
	Series       map[string]*SeriesSums
	SeriesActive bool
}

// Stats is the request counts and token sums per bucket.
type Stats struct {
	Period, Trunc, Start string
	Buckets              []*Bucket
	RetentionDays        *int
}

// StatsWindow is the bucket unit and the window start of a period: 1d is the last 24 hours by
// hour, starting on the hour; 30d is 30 days by day; anything else is 7 days by day.
func StatsWindow(period string, now time.Time) (string, time.Time) {
	switch period {
	case "1d":
		return "hour", now.Truncate(time.Hour).Add(-23 * time.Hour)
	case "30d":
		return "day", now.AddDate(0, 0, -30)
	}
	return "day", now.AddDate(0, 0, -7)
}

// Stats is the counts by status and token sums per hour (1d) or day, optionally
// split by model or operation. splitBy is "", "model" or "operation".
func (s *Service) Stats(ctx context.Context, rc *engine.RequestContext, bankID, operation, callType, period, splitBy string) (*Stats, error) {
	ctx, err := s.requireBank(ctx, rc, bankID)
	if err != nil {
		return nil, err
	}
	now := s.e.Clock.Now().UTC()
	trunc, start := StatsWindow(period, now)
	where := []string{"bank_id = $1", "started_at >= $2"}
	params := []any{bankID, start}
	if operation != "" {
		where = append(where, "operation = $3")
		params = append(params, operation)
	}
	if callType != "" {
		clause, err := CallTypeClause(callType)
		if err != nil {
			return nil, err
		}
		where = append(where, clause)
	}
	seriesSQL := "''"
	switch splitBy {
	case "":
	case "model", "operation":
		seriesSQL = fmt.Sprintf("COALESCE(%s, 'unknown')", splitBy)
	default:
		return nil, fmt.Errorf("split_by %q", splitBy)
	}
	out := &Stats{Period: period, Trunc: trunc, Start: pyfmt.Isoformat(start), RetentionDays: RetentionDays(&s.e.Config.Static)}
	var recs []pg.Record
	err = s.withConn(ctx, func(c *tx.Conn) error {
		rows, err := c.Query(ctx, fmt.Sprintf(`
                SELECT date_trunc('%s', started_at) AS bucket,
                       status,
                       %s AS series,
                       COUNT(*) AS count,
                       COALESCE(SUM(input_tokens), 0) AS input_tokens,
                       COALESCE(SUM(output_tokens), 0) AS output_tokens,
                       COALESCE(SUM(cached_tokens), 0) AS cached_tokens,
                       COALESCE(SUM(thoughts_tokens), 0) AS thoughts_tokens,
                       COALESCE(SUM(total_tokens), 0) AS total_tokens,
                       COALESCE(SUM(duration_ms), 0) AS duration_ms
                FROM %s
                WHERE %s
                GROUP BY bucket, status, series
                ORDER BY bucket ASC
                `, trunc, seriesSQL, s.e.Names.Table(ctx, "llm_requests"), strings.Join(where, " AND ")), params...)
		if err != nil {
			return err
		}
		recs, err = pg.CollectRecords(rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	byKey := map[string]*Bucket{}
	for _, r := range recs {
		key, _ := pg.Iso(r.Get("bucket")).(string)
		b := byKey[key]
		if b == nil {
			b = &Bucket{Time: key, Statuses: map[string]int64{}, Series: map[string]*SeriesSums{}, SeriesActive: splitBy != ""}
			byKey[key] = b
			out.Buckets = append(out.Buckets, b)
		}
		n := r.Get("count").(int64)
		status, _ := r.Get("status").(string)
		if _, ok := b.Statuses[status]; !ok {
			b.StatusKeys = append(b.StatusKeys, status)
		}
		b.Statuses[status] += n
		b.Total += n
		ms := r.Get("duration_ms").(int64)
		b.DurationMs += ms
		total, thoughts := r.Get("total_tokens").(int64), r.Get("thoughts_tokens").(int64)
		if splitBy != "" {
			series, _ := r.Get("series").(string)
			sums := b.Series[series]
			if sums == nil {
				sums = &SeriesSums{}
				b.Series[series] = sums
				b.SeriesKeys = append(b.SeriesKeys, series)
			}
			sums.Calls += n
			sums.Tokens += total + thoughts
			if status == "error" {
				sums.Errors += n
			}
			sums.DurationMs += ms
		}
		b.Tokens.Input += r.Get("input_tokens").(int64)
		b.Tokens.Output += r.Get("output_tokens").(int64)
		b.Tokens.Cached += r.Get("cached_tokens").(int64)
		b.Tokens.Thoughts += thoughts
		b.Tokens.Total += total
	}
	return out, nil
}

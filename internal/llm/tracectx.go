package llm

import (
	"context"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// TraceContext attributes the model calls of one operation run: they share TraceID and point at
// OperationSpanID. Nil BankID and Operation mean None; empty TraceID and OperationSpanID mean
// None. The memory ids accumulate from the run's writers and are patched onto its rows at the end.
type TraceContext struct {
	BankID          *string
	Operation       *string
	Metadata        *pyjson.OrderedMap
	TraceID         string
	OperationSpanID string

	mu      sync.Mutex
	created []string
	source  []string
}

// NewTraceContext is a fresh run with its own trace id and operation span; metadata is copied.
func NewTraceContext(bankID, operation *string, metadata *pyjson.OrderedMap) *TraceContext {
	return &TraceContext{
		BankID:          bankID,
		Operation:       operation,
		Metadata:        copyMap(metadata),
		TraceID:         ids.NewUUID().String(),
		OperationSpanID: ids.NewUUID().String(),
	}
}

func copyMap(m *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	if m != nil {
		for k, v := range m.All() {
			out.Set(k, v)
		}
	}
	return out
}

// MemoryIDs is a snapshot of the created and source memory ids recorded so far.
func (tc *TraceContext) MemoryIDs() (created, source []string) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return append([]string(nil), tc.created...), append([]string(nil), tc.source...)
}

type traceCtxKey struct{}

// WithTraceContext binds tc for the calls made under the returned context.
func WithTraceContext(ctx context.Context, tc *TraceContext) context.Context {
	return context.WithValue(ctx, traceCtxKey{}, tc)
}

// TraceContextFrom is the bound run, or nil.
func TraceContextFrom(ctx context.Context) *TraceContext {
	tc, _ := ctx.Value(traceCtxKey{}).(*TraceContext)
	return tc
}

// OperationRun binds a fresh run for operation unless one is already bound, which is then joined.
func OperationRun(ctx context.Context, bankID *string, operation string) context.Context {
	if TraceContextFrom(ctx) != nil {
		return ctx
	}
	return WithTraceContext(ctx, NewTraceContext(bankID, &operation, nil))
}

func eqStrPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// OperationTraceContext is the run a configured provider attributes its calls to: none without
// bank, operation and metadata; the bound run when it is the same operation of the same bank and
// no metadata is given; otherwise a fresh one.
func OperationTraceContext(ctx context.Context, bankID, operation *string, metadata *pyjson.OrderedMap) *TraceContext {
	empty := metadata == nil || metadata.Len() == 0
	if bankID == nil && operation == nil && empty {
		return nil
	}
	if bound := TraceContextFrom(ctx); bound != nil && eqStrPtr(bound.Operation, operation) && eqStrPtr(bound.BankID, bankID) && empty {
		return bound
	}
	return NewTraceContext(bankID, operation, metadata)
}

// RecordCreatedMemoryIDs adds output memory ids to the bound run; no-op without one.
func RecordCreatedMemoryIDs(ctx context.Context, memIDs []string) {
	if tc := TraceContextFrom(ctx); tc != nil {
		tc.mu.Lock()
		tc.created = append(tc.created, memIDs...)
		tc.mu.Unlock()
	}
}

// RecordSourceMemoryIDs adds consumed memory ids to the bound run; no-op without one.
func RecordSourceMemoryIDs(ctx context.Context, memIDs []string) {
	if tc := TraceContextFrom(ctx); tc != nil {
		tc.mu.Lock()
		tc.source = append(tc.source, memIDs...)
		tc.mu.Unlock()
	}
}

type callMetadataKey struct{}

// WithCallMetadata binds per-call caller metadata (document_id for retain extraction), merged
// over the run's metadata on the call's row.
func WithCallMetadata(ctx context.Context, m *pyjson.OrderedMap) context.Context {
	return context.WithValue(ctx, callMetadataKey{}, m)
}

// CallMetadataFrom is the bound per-call metadata, or nil.
func CallMetadataFrom(ctx context.Context) *pyjson.OrderedMap {
	m, _ := ctx.Value(callMetadataKey{}).(*pyjson.OrderedMap)
	return m
}

type backgroundOperationKey struct{}

// WithBackgroundOperation binds the async operation whose task runs: every traced call inside records it as
// metadata.operation_id, over any per-call metadata.
func WithBackgroundOperation(ctx context.Context, operationID string) context.Context {
	return context.WithValue(ctx, backgroundOperationKey{}, operationID)
}

// BackgroundOperationFrom is the bound operation id, or "".
func BackgroundOperationFrom(ctx context.Context) string {
	id, _ := ctx.Value(backgroundOperationKey{}).(string)
	return id
}

type bankIDKey struct{}

// WithBankID binds the bank of the bank-scoped operation running in ctx (nil: none).
func WithBankID(ctx context.Context, bankID *string) context.Context {
	return context.WithValue(ctx, bankIDKey{}, bankID)
}

// BankIDFrom is the bank bound by WithBankID, or nil.
func BankIDFrom(ctx context.Context) *string {
	b, _ := ctx.Value(bankIDKey{}).(*string)
	return b
}

type inputTokensSink struct {
	mu sync.Mutex
	n  int64
}

type inputTokensKey struct{}

// AddProviderInputTokens reports billed input tokens for the embedding or rerank call traced in
// ctx; no-op outside one or for a zero count.
func AddProviderInputTokens(ctx context.Context, n int64) {
	if s, ok := ctx.Value(inputTokensKey{}).(*inputTokensSink); ok && n != 0 {
		s.mu.Lock()
		s.n += n
		s.mu.Unlock()
	}
}

type retriedAttemptKey struct{}

// WithRetriedAttempt binds record to the embedding or rerank call traced under the returned context:
// RecordRetriedAttempt hands it every failed attempt that is about to be retried.
func WithRetriedAttempt(ctx context.Context, record func(ctx context.Context, err error, d time.Duration)) context.Context {
	return context.WithValue(ctx, retriedAttemptKey{}, record)
}

// RecordRetriedAttempt traces an attempt of duration d that failed with err and is about to be
// retried; no-op outside a traced embedding or rerank call.
func RecordRetriedAttempt(ctx context.Context, err error, d time.Duration) {
	if record, ok := ctx.Value(retriedAttemptKey{}).(func(context.Context, error, time.Duration)); ok {
		record(ctx, err, d)
	}
}

// ModelCallRecord is a traced embedding or rerank call: the chat record plus how many texts went
// in and the request the row shows as its input.
type ModelCallRecord struct {
	CallRecord
	InputCount      int
	StructuredInput any
}

// ModelCallRecorder writes traced embedding and rerank calls.
type ModelCallRecorder interface {
	RecordModelCall(ctx context.Context, r ModelCallRecord)
}

// ModelOwner labels a traced model call.
type ModelOwner struct{ Provider, Model string }

// TraceModelCall runs an embedding or rerank call and records it: request is the row's input,
// outputOf (nil: none) picks the row's output from a successful result.
func TraceModelCall[T any](ctx context.Context, rec ModelCallRecorder, owner ModelOwner, scope string, inputCount int,
	request any, call func(context.Context) (T, error), outputOf func(T) any) (T, error) {
	sink := &inputTokensSink{}
	start := clock.MonoNow()
	cctx := context.WithValue(ctx, inputTokensKey{}, sink)
	if rec != nil {
		cctx = WithRetriedAttempt(cctx, func(_ context.Context, err error, d time.Duration) {
			rec.RecordModelCall(ctx, ModelCallRecord{
				CallRecord:      CallRecord{Provider: owner.Provider, Model: owner.Model, Scope: scope, Duration: d, Err: err},
				InputCount:      inputCount,
				StructuredInput: request,
			})
		})
	}
	res, err := call(cctx)
	if rec != nil {
		var out any
		if outputOf != nil && err == nil {
			out = outputOf(res)
		}
		sink.mu.Lock()
		n := sink.n
		sink.mu.Unlock()
		rec.RecordModelCall(ctx, ModelCallRecord{
			CallRecord: CallRecord{
				Provider: owner.Provider, Model: owner.Model, Scope: scope, ResponseContent: out,
				Usage: TokenUsage{InputTokens: n}, Duration: clock.Since(start), Err: err,
			},
			InputCount:      inputCount,
			StructuredInput: request,
		})
	}
	return res, err
}

// SafetySettingsField is the bank configuration field WithSafetySettings takes.
const SafetySettingsField = "llm_gemini_safety_settings"

type safetySettingsKey struct{}

// WithSafetySettings binds the bank's SafetySettingsField (a decoded JSON list; nil: the
// provider's own) to the calls made under the returned context.
func WithSafetySettings(ctx context.Context, settings any) context.Context {
	return context.WithValue(ctx, safetySettingsKey{}, settings)
}

// SafetySettingsFrom is the value bound by WithSafetySettings, or nil.
func SafetySettingsFrom(ctx context.Context) any { return ctx.Value(safetySettingsKey{}) }

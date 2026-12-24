// Package tracing sends OpenTelemetry spans to a collector over OTLP/HTTP (HINDSIGHT_API_OTEL_*). Off, which is
// the default, Start returns a nil *Span, and every method of a nil *Span does nothing.
package tracing

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const (
	flagSampled = 0x01
	flagRandom  = 0x02
)

// Kind is the OTLP span kind.
type Kind int

const (
	Internal Kind = 1
	Server   Kind = 2
)

// StatusCode is the OTLP status of a span.
type StatusCode int

const (
	StatusUnset StatusCode = iota
	StatusOK
	StatusError
)

// SpanContext is what a span hands to its children, in this process or another.
type SpanContext struct {
	TraceID    [16]byte
	SpanID     [8]byte
	Flags      byte
	TraceState string
	Remote     bool
}

// Valid reports whether both ids are set.
func (c SpanContext) Valid() bool { return c.TraceID != [16]byte{} && c.SpanID != [8]byte{} }

// Attr holds a text or, when marked so, a number or a flag.
type Attr struct {
	key           string
	str           string
	num           int64
	isInt, isBool bool
	flag          bool
}

// Str and Int make the attributes of an event.
func Str(key, v string) Attr       { return Attr{key: key, str: v} }
func Int(key string, v int64) Attr { return Attr{key: key, num: v, isInt: true} }

func boolean(key string, v bool) Attr { return Attr{key: key, flag: v, isBool: true} }

type event struct {
	name  string
	at    time.Time
	attrs []Attr
}

type scope struct{ name, version, schemaURL string }

var (
	hindsightScope = &scope{name: "hindsight_api.tracing"}
	httpScope      = &scope{name: "opentelemetry.instrumentation.fastapi", version: "0.66b2",
		schemaURL: "https://opentelemetry.io/schemas/1.11.0"}
	mcpScope = &scope{name: "fastmcp"}
)

// Span is one operation of a trace. A span that is not sampled only hands on its context.
type Span struct {
	p      *Provider // nil when not sampled
	sc     SpanContext
	parent SpanContext
	scope  *scope
	kind   Kind
	start  time.Time

	mu        sync.Mutex
	name      string
	end       time.Time
	ended     bool
	attrs     []Attr
	events    []event
	status    StatusCode
	statusMsg string

	traceState string // as exported
}

// Provider makes spans and exports the finished ones in batches.
type Provider struct {
	resource []Attr
	sample   func(parent SpanContext, traceID [16]byte) bool
	clock    clock.Clock
	ids      *ids.Generator
	batch    *batcher
	excluded func(url string) bool
}

var current atomic.Pointer[Provider]

// Enabled reports whether tracing is on.
func Enabled() bool { return current.Load() != nil }

type spanKey struct{}

// ContextOf is the context of the span current in ctx; it is not Valid when there is none.
func ContextOf(ctx context.Context) SpanContext {
	if s, _ := ctx.Value(spanKey{}).(*Span); s != nil {
		return s.sc
	}
	return SpanContext{}
}

// TraceID is the trace id of the span current in ctx in hex, "" without one.
func TraceID(ctx context.Context) string {
	if !Enabled() {
		return ""
	}
	if c := ContextOf(ctx); c.Valid() {
		return hex.EncodeToString(c.TraceID[:])
	}
	return ""
}

// Start opens a span under the one current in ctx and makes it current.
func Start(ctx context.Context, name string) (context.Context, *Span) {
	p := current.Load()
	if p == nil {
		return ctx, nil
	}
	s := p.newSpan(ctx, hindsightScope, name, Internal, p.clock.Now())
	return context.WithValue(ctx, spanKey{}, s), s
}

// StartMCP opens the server span of one MCP request, for WithSpan: the SDK may run the request on a context of its own.
func StartMCP(ctx context.Context, method string) *Span {
	p := current.Load()
	if p == nil {
		return nil
	}
	return p.newSpan(ctx, mcpScope, method, Server, p.clock.Now())
}

// WithSpan makes s current in ctx.
func WithSpan(ctx context.Context, s *Span) context.Context {
	return context.WithValue(ctx, spanKey{}, s)
}

// StartLeaf opens a span under the one current in ctx, which stays current: spans opened meanwhile are its siblings.
func StartLeaf(ctx context.Context, name string) *Span {
	p := current.Load()
	if p == nil {
		return nil
	}
	return p.newSpan(ctx, hindsightScope, name, Internal, p.clock.Now())
}

// StartOperation opens the parent span of a Hindsight operation (retain, reflect, consolidation, ...).
func StartOperation(ctx context.Context, operation, bankID string) (context.Context, *Span) {
	if !Enabled() {
		return ctx, nil
	}
	ctx, s := Start(ctx, "hindsight."+operation)
	s.SetStr("hindsight.operation", operation)
	if bankID != "" {
		s.SetStr("hindsight.bank_id", bankID)
	}
	return ctx, s
}

// RecordFinished exports a span of the given duration that ends now.
func RecordFinished(ctx context.Context, name string, d time.Duration, fill func(*Span)) {
	p := current.Load()
	if p == nil {
		return
	}
	end := p.clock.Now()
	s := p.newSpan(ctx, hindsightScope, name, Internal, end.Add(-d))
	if s.Recording() {
		fill(s)
		s.endAt(end)
	}
}

func (p *Provider) newSpan(ctx context.Context, sco *scope, name string, kind Kind, start time.Time) *Span {
	parent := ContextOf(ctx)
	s := &Span{scope: sco, name: name, kind: kind, start: start}
	if parent.Valid() {
		s.parent = parent
		s.sc.TraceID, s.sc.TraceState, s.sc.Flags = parent.TraceID, parent.TraceState, parent.Flags&flagRandom
	} else {
		p.fill(s.sc.TraceID[:])
		s.sc.Flags = flagRandom
	}
	p.fill(s.sc.SpanID[:])
	if !p.sample(s.parent, s.sc.TraceID) {
		return s
	}
	s.sc.Flags |= flagSampled
	s.p = p
	s.attrs = make([]Attr, 0, 8)
	// Collectors route by this attribute, so every span of a bank's operation carries it.
	bank := llm.BankIDFrom(ctx)
	if tc := llm.TraceContextFrom(ctx); tc != nil && tc.BankID != nil && *tc.BankID != "" {
		bank = tc.BankID
	}
	if bank != nil && *bank != "" {
		s.attrs = append(s.attrs, Str("hindsight.bank_id", *bank))
	}
	return s
}

func (p *Provider) fill(b []byte) {
	for {
		p.ids.Fill(b)
		for _, x := range b {
			if x != 0 {
				return
			}
		}
	}
}

// Recording reports whether the span will be exported; ask before computing a costly attribute.
func (s *Span) Recording() bool { return s != nil && s.p != nil }

func (s *Span) set(a Attr) {
	if !s.Recording() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	for i := range s.attrs {
		if s.attrs[i].key == a.key {
			s.attrs[i] = a
			return
		}
	}
	s.attrs = append(s.attrs, a)
}

// SetStr and SetInt set an attribute, over an earlier value of the same key.
func (s *Span) SetStr(key, v string)       { s.set(Str(key, v)) }
func (s *Span) SetInt(key string, v int64) { s.set(Int(key, v)) }
func (s *Span) SetBool(key string, v bool) { s.set(boolean(key, v)) }

// SetName renames the span.
func (s *Span) SetName(name string) {
	if s.Recording() {
		s.mu.Lock()
		s.name = name
		s.mu.Unlock()
	}
}

// SetStatus sets the outcome; OK is final. msg is kept for an error only.
func (s *Span) SetStatus(code StatusCode, msg string) {
	if !s.Recording() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || s.status == StatusOK || code == StatusUnset {
		return
	}
	s.status, s.statusMsg = code, ""
	if code == StatusError {
		s.statusMsg = msg
	}
}

// AddEvent records an event at the present time.
func (s *Span) AddEvent(name string, attrs ...Attr) {
	if !s.Recording() {
		return
	}
	at := s.p.clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.events = append(s.events, event{name, at, attrs})
	}
}

// RecordError records err as an exception event. Go has no traceback: exception.stacktrace is its last line.
func (s *Span) RecordError(err error) {
	if !s.Recording() {
		return
	}
	s.RecordException(exceptionType(err), pyerrors.Str(err))
}

// RecordException records an exception of the full class name typ.
func (s *Span) RecordException(typ, msg string) {
	s.AddEvent("exception", Str("exception.type", typ), Str("exception.message", msg),
		Str("exception.stacktrace", typ+": "+msg+"\n"), Str("exception.escaped", "False"))
}

// End finishes the span and queues it for export.
func (s *Span) End() {
	if s.Recording() {
		s.endAt(s.p.clock.Now())
	}
}

// Finish is End for a span whose work returned err: an error other than a cancellation is recorded and sets the status.
func (s *Span) Finish(err error) {
	if !s.Recording() {
		return
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		s.RecordError(err)
		s.SetStatus(StatusError, pyerrors.Class(err)+": "+pyerrors.Str(err))
	}
	s.End()
}

func (s *Span) endAt(t time.Time) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended, s.end = true, t
	s.mu.Unlock()
	s.p.batch.emit(s)
}

func low64(id [16]byte) uint64 { return binary.BigEndian.Uint64(id[8:]) }

package tracing

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	maxTraceparent    = 512
	maxTracestate     = 8192
	maxTracestateKeys = 32
)

var (
	traceparentRE = regexp.MustCompile(`^[ \t]*([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})(?:(-.*)|[ \t]*)$`)
	memberRE      = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^([a-z][_0-9a-z\-\*\/]{0,255}|[a-z0-9][_0-9a-z\-\*\/]{0,240}@[a-z][_0-9a-z\-\*\/]{0,13})` +
			`=([\x20-\x2b\x2d-\x3c\x3e-\x7e]{0,255}[\x21-\x2b\x2d-\x3c\x3e-\x7e])$`)
	})
)

// extract is the W3C trace context of a traceparent and its tracestate values; it is not Valid when they carry none.
func extract(traceparent string, tracestate []string) SpanContext {
	var c SpanContext
	if traceparent == "" {
		return c
	}
	if len(traceparent) > maxTraceparent {
		slog.Warn(fmt.Sprintf("traceparent header exceeded the maximum length of %d characters", maxTraceparent))
		return c
	}
	m := traceparentRE.FindStringSubmatch(traceparent)
	if m == nil || m[1] == "ff" || m[1] == "00" && m[5] != "" {
		return c
	}
	var flags [1]byte
	_, _ = hex.Decode(c.TraceID[:], []byte(m[2]))
	_, _ = hex.Decode(c.SpanID[:], []byte(m[3]))
	_, _ = hex.Decode(flags[:], []byte(m[4]))
	if !c.Valid() {
		return SpanContext{}
	}
	c.Flags, c.Remote, c.TraceState = flags[0], true, parseTracestate(tracestate)
	return c
}

// parseTracestate normalizes the header; one malformed or duplicate member discards all of it.
func parseTracestate(headers []string) string {
	joined := strings.Join(headers, ",")
	if len(joined) > maxTracestate {
		slog.Warn(fmt.Sprintf("tracestate header exceeded the maximum length of %d characters", maxTracestate))
		return ""
	}
	var members []string
	seen := map[string]bool{}
	for _, member := range strings.Split(joined, ",") {
		if member = strings.Trim(member, " \t"); member == "" {
			continue
		}
		m := memberRE().FindStringSubmatch(member)
		if m == nil || seen[m[1]] {
			return ""
		}
		seen[m[1]] = true
		members = append(members, member)
	}
	if len(members) > maxTracestateKeys {
		return ""
	}
	return strings.Join(members, ",")
}

func (c SpanContext) traceparent() string {
	return fmt.Sprintf("00-%x-%x-%02x", c.TraceID, c.SpanID, c.Flags)
}

func withRemote(ctx context.Context, c SpanContext) context.Context {
	if !c.Valid() {
		return ctx
	}
	return context.WithValue(ctx, spanKey{}, &Span{sc: c})
}

// taskKey is the task payload's trace context: what lets the worker continue the trace of the request that queued it.
const taskKey = "_traceparent"

// InjectTask stores the context of the span current in ctx in a task payload; with tracing off the payload is not touched.
func InjectTask(ctx context.Context, payload *pyjson.OrderedMap) {
	if !Enabled() {
		return
	}
	c := ContextOf(ctx)
	if !c.Valid() {
		return
	}
	carrier := pyjson.NewOrderedMap()
	carrier.Set("traceparent", c.traceparent())
	if c.TraceState != "" {
		carrier.Set("tracestate", c.TraceState)
	}
	payload.Set(taskKey, carrier)
}

// ExtractTask makes the context stored in a task payload current; a payload without one leaves ctx as it is.
func ExtractTask(ctx context.Context, payload *pyjson.OrderedMap) context.Context {
	if !Enabled() {
		return ctx
	}
	v, _ := payload.Get(taskKey)
	carrier, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return ctx
	}
	text := func(key string) string {
		v, _ := carrier.Get(key)
		s, _ := v.(string)
		return s
	}
	return withRemote(ctx, extract(text("traceparent"), []string{text("tracestate")}))
}

// StartServer opens the span of an incoming request, under the caller's when its headers carry one, and makes it
// current. A request to an excluded URL gets none, and its headers are not read.
func StartServer(ctx context.Context, header http.Header, url string) (context.Context, *Span) {
	p := current.Load()
	if p == nil || p.excluded(url) {
		return ctx, nil
	}
	ctx = withRemote(ctx, extract(header.Get("Traceparent"), header["Tracestate"]))
	s := p.newSpan(ctx, httpScope, "", Server, p.clock.Now())
	return context.WithValue(ctx, spanKey{}, s), s
}

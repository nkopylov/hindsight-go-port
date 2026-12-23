// Package tools holds the bodies of the MCP tools: argument decoding through internal/mcp/args,
// the engine call, and the result and error payloads of both endpoints.
package tools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/args"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Tools runs tool bodies against an Engine; Call is the server's ToolFunc.
type Tools struct {
	Engine Engine
	// Sessions backs list_sessions, search_sessions and get_session.
	Sessions *SessionTools
	// Knowledge backs the knowledge-bank tools; nil while knowledge banks are off.
	Knowledge KnowledgeBanks
	// Logger receives the failure log lines; slog.Default when nil.
	Logger *slog.Logger
}

type handler func(ctx context.Context, x *call, a any) (*server.Result, error)

var registry = map[string]handler{}

func register[T any](name string, f func(ctx context.Context, x *call, a *T) (*server.Result, error)) {
	registry[name] = func(ctx context.Context, x *call, a any) (*server.Result, error) { return f(ctx, x, a.(*T)) }
}

// Ported reports whether the canonical tool name has a body here.
func Ported(name string) bool {
	_, ok := registry[name]
	return ok
}

// Call decodes the arguments and runs the tool. A refused argument object and an exception that
// escapes a tool body come back as errors, which the server sends as isError results.
func (t *Tools) Call(ctx context.Context, c *server.Call) (*server.Result, error) {
	h, ok := registry[c.Tool]
	if !ok {
		return nil, escaped(c.Tool, errors.New("tool body not ported"))
	}
	a, err := args.Decode(catalog.Mode(c.Endpoint), c.Tool, c.Arguments)
	if err != nil {
		return nil, err
	}
	return h(ctx, &call{Tools: t, c: c, multi: c.Endpoint == server.Multi}, a)
}

// escaped is FastMCP's answer to an exception raised out of a tool body.
func escaped(tool string, err error) error {
	r, _ := pyfmt.Repr(tool)
	return fmt.Errorf("Error calling tool %s: %w", r, err)
}

type call struct {
	*Tools
	c     *server.Call
	multi bool
}

func (x *call) rc() *engine.RequestContext { return x.c.RC }

func (x *call) log() *slog.Logger {
	if x.Logger != nil {
		return x.Logger
	}
	return slog.Default()
}

// resolveBank is the target bank: a bank id passed as an argument goes through alias resolution
// (the session bank already did at the transport), and a memory tool refuses a knowledge bank. ok is
// false when there is no bank at all.
func (x *call) resolveBank(ctx context.Context, explicit *string) (bank string, ok bool, err error) {
	bank = x.c.Bank
	switch {
	case explicit != nil:
		if bank, err = x.Engine.ResolveBankAlias(ctx, x.rc(), *explicit); err != nil {
			return "", true, err
		}
	case bank == "":
		return "", false, nil
	}
	if bank != "" && !catalog.KnowledgeTools[x.c.Tool] {
		if err := x.Engine.RefuseKnowledgeBank(ctx, x.rc(), bank); err != nil {
			return "", true, err
		}
	}
	return bank, true, nil
}

// toolError is a normal negative answer ("not found"): reported without a log line.
type toolError struct{ msg string }

func (e *toolError) Error() string { return e.msg }

func notFound(format string, a ...any) error { return &toolError{fmt.Sprintf(format, a...)} }

// valuePolicy is how a tool logs a failure that is not a toolError or a ValidationError.
type valuePolicy int

const (
	fault valuePolicy = iota
	rejection
	expected
)

type spec struct {
	bankID *string
	// compact is indent=None for the bank-id endpoint's success text.
	compact bool
	// extra are the key/value pairs added beside "error".
	extra  []any
	action string
	policy valuePolicy
}

// run is the shared tool wrapper: resolve the bank, run body, and shape its value or error.
func (x *call) run(ctx context.Context, s spec, body func(bank string) (any, error)) (*server.Result, error) {
	bank, ok, err := x.resolveBank(ctx, s.bankID)
	if err == nil && !ok {
		return x.fail("No bank_id configured", s.extra...)
	}
	var v any
	if err == nil {
		v, err = body(bank)
	}
	if err != nil {
		x.logFailure(s, err)
		return x.fail(err.Error(), s.extra...)
	}
	if x.multi {
		text, err := TextJSON(v, !s.compact)
		if err != nil {
			x.logFailure(s, err)
			return x.fail(err.Error(), s.extra...)
		}
		return &server.Result{Text: text}, nil
	}
	return x.dict(v)
}

func (x *call) logFailure(s spec, err error) {
	var te *toolError
	var ve *ValidationError
	switch {
	case errors.As(err, &te):
	case errors.As(err, &ve):
		x.log().Warn(fmt.Sprintf("Operation rejected: %s", err))
	case s.policy == rejection:
		x.log().Warn(fmt.Sprintf("Operation rejected: %s", err))
	case s.policy == expected:
	default:
		x.log().Error(fmt.Sprintf("Error %s: %s", s.action, err))
	}
}

// dict sends a dict result: pydantic text plus the same object as structuredContent.
func (x *call) dict(v any) (*server.Result, error) {
	b, err := StructuredJSON(v)
	if err != nil {
		return nil, err
	}
	return &server.Result{Text: string(b), Structured: b}, nil
}

// fail is a tool-level error, sent as a success: {"error": msg, **extra}.
func (x *call) fail(msg string, extra ...any) (*server.Result, error) {
	m := om("error", msg)
	for i := 0; i+1 < len(extra); i += 2 {
		m.Set(extra[i].(string), extra[i+1])
	}
	if x.multi {
		text, err := pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return nil, err
		}
		return &server.Result{Text: text}, nil
	}
	return x.dict(m)
}

// text sends a plain text result.
func (x *call) text(s string) (*server.Result, error) { return &server.Result{Text: s}, nil }

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i+1 < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// merge is {**base, **more}: a key of more that base has keeps base's position.
func merge(base, more *pyjson.OrderedMap) *pyjson.OrderedMap {
	if more != nil {
		for k, v := range more.All() {
			base.Set(k, v)
		}
	}
	return base
}

func strList(l []string) []any {
	if l == nil {
		return nil
	}
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

package agentcli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// turn is one answer of a program.
type turn struct {
	text         string
	usage        llm.TokenUsage
	finishReason string
	// cut is a reply the token limit ended: its JSON is not repaired.
	cut bool
}

// base is the call loop the providers share: attempts, retries and trace records.
type base struct {
	provider, model string
	// title names the provider in log lines, stage in the task's stage.
	title, stage string
	// attempt runs the program once.
	attempt func(ctx context.Context, p llm.CallParams) (turn, error)
	// check refuses an answer before it is read (optional).
	check func(p llm.CallParams, t turn) error
	// final tells an error no retry can mend, as the caller should see it.
	final func(err error) (error, bool)

	Recorder llm.Recorder
	// Sleep replaces the backoff sleep in tests.
	Sleep func(context.Context, time.Duration) error
}

// SupportsAttemptScopedConcurrency is true: permits are held while the program runs.
func (b *base) SupportsAttemptScopedConcurrency() bool { return true }

// Cleanup does nothing: a call leaves nothing open, and Shutdown ends what the process keeps.
func (b *base) Cleanup() error { return nil }

// Call runs the program with up to MaxRetries retries and an exponential backoff without jitter.
func (b *base) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	started := clock.MonoNow()
	for attempt := 0; ; attempt++ {
		attemptStarted := clock.MonoNow()
		var usage llm.TokenUsage
		t, err := b.permitted(ctx, p, attempt)
		var result any
		if err == nil {
			usage = t.usage
			llm.SetResponseUsage(ctx, usage)
			result, err = b.result(p, t)
		}
		if err == nil {
			b.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, ResponseContent: openaicompat.SpanText(result),
				Usage: usage, Duration: clock.Since(started), FinishReason: t.finishReason})
			return llm.Result{Content: result, Usage: usage}, nil
		}
		if ctx.Err() != nil {
			return llm.Result{}, ctx.Err()
		}
		if ferr, ok := b.permanent(err); ok {
			return llm.Result{}, ferr
		}
		if attempt >= p.MaxRetries {
			slog.ErrorContext(ctx, fmt.Sprintf("%s error after %d attempts: %s", b.title, p.MaxRetries+1, err))
			return llm.Result{}, err
		}
		slog.WarnContext(ctx, fmt.Sprintf("%s error (attempt %d/%d): %s", b.title, attempt+1, p.MaxRetries+1, err))
		b.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: p.Messages, Usage: usage, Duration: clock.Since(attemptStarted), Err: err})
		llm.SetResponseUsage(ctx, llm.TokenUsage{})
		if err := b.sleep(ctx, math.Min(p.InitialBackoff*math.Ldexp(1, attempt), p.MaxBackoff)); err != nil {
			return llm.Result{}, err
		}
	}
}

// permitted runs one attempt with the attempt permits held; a failed one leaves the stage marked ".backoff".
func (b *base) permitted(ctx context.Context, p llm.CallParams, attempt int) (t turn, err error) {
	if p.AttemptPermits != nil {
		release, aerr := p.AttemptPermits(ctx)
		if aerr != nil {
			return turn{}, aerr
		}
		defer func() {
			if s, ok := stage.Get(ctx); err != nil && ok && !strings.HasSuffix(s, ".backoff") {
				stage.Set(ctx, s+".backoff")
			}
			release()
		}()
	}
	stage.Set(ctx, fmt.Sprintf("llm.%s.%s.attempt=%d/%d", b.stage, p.Scope, attempt+1, p.MaxRetries+1))
	return b.attempt(ctx, p)
}

func (b *base) result(p llm.CallParams, t turn) (any, error) {
	if b.check != nil {
		if err := b.check(p, t); err != nil {
			return nil, err
		}
	}
	if p.ResponseFormat == nil {
		return t.text, nil
	}
	return openaicompat.ParseJSONReply(t.text, p, !t.cut)
}

func (b *base) permanent(err error) (error, bool) {
	var (
		invalid *pyerrors.ValidationError
		policy  *llm.ContentPolicyError
		auth    *llm.AuthError
		reset   *llm.RateLimitResetError
		decode  *pyjson.DecodeError
	)
	switch {
	case errors.As(err, &invalid), errors.As(err, &policy), errors.As(err, &auth), errors.As(err, &reset):
		return err, true
	case errors.As(err, &decode), b.final == nil:
		return nil, false
	}
	return b.final(err)
}

func (b *base) record(ctx context.Context, r llm.CallRecord) {
	r.Provider, r.Model = b.provider, b.model
	r.Measure(ctx)
	if b.Recorder != nil {
		b.Recorder.RecordLLMCall(ctx, r)
	}
}

func (b *base) sleep(ctx context.Context, secs float64) error {
	d := seconds(secs)
	if b.Sleep != nil {
		return b.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// verify is the startup probe: one short call without retries.
func (b *base) verify(ctx context.Context, prompt, failed string) error {
	n := 10
	_, err := b.Call(ctx, llm.CallParams{
		Messages:            []llm.Message{{Role: "user", Content: prompt}},
		MaxCompletionTokens: &n,
		InitialBackoff:      llm.DefaultInitialBackoff,
		MaxBackoff:          llm.DefaultMaxBackoff,
		Scope:               "verification",
	})
	if err != nil {
		return &openaicompat.VerifyError{Msg: failed + ": " + err.Error(), Err: err}
	}
	return nil
}

// providerSchema is the JSON schema of a structured call, nil for a text one.
func providerSchema(p llm.CallParams) *pyjson.OrderedMap {
	if f, ok := p.ResponseFormat.(interface{ Provider() *pyjson.OrderedMap }); ok {
		return f.Provider()
	}
	return nil
}

func schemaInstruction(p llm.CallParams) string {
	s := providerSchema(p)
	if s == nil {
		return ""
	}
	return "\n\nYou must respond with valid JSON matching this schema:\n" + openaicompat.CompactJSON(s) +
		"\n\nRespond with ONLY the JSON, no markdown formatting."
}

// dumps is json.dumps(v).
func dumps(v any) (string, error) { return pyjson.Dumps(v, pyjson.Options{EnsureASCII: true}) }

func runtimeError(msg string) error { return openaicompat.PyError("RuntimeError", msg) }

func get(v any, key string) any {
	if m, ok := v.(*pyjson.OrderedMap); ok {
		x, _ := m.Get(key)
		return x
	}
	return nil
}

type provider interface {
	llm.Interface
	common() *base
}

func (b *base) common() *base { return b }

// New builds the named provider; rec traces its calls (nil: untraced).
func New(name string, o Options, rec llm.Recorder) (llm.Interface, error) {
	p, err := build(name, o)
	if err != nil {
		return nil, err
	}
	p.common().Recorder = rec
	return p, nil
}

func build(name string, o Options) (p provider, err error) {
	switch name {
	case "claude-code":
		p, err = NewClaude(o)
	case "cursor":
		p, err = NewCursor(o)
	case "antigravity":
		p, err = NewAntigravity(o)
	default:
		p, err = NewCopilot(o)
	}
	return p, err
}

package llm

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// Provider wraps one implementation with the operation's retry defaults, the server-level
// strict-schema flag, the shared concurrency permits, failure tracing and output sanitizing.
type Provider struct {
	Name     string
	Model    string
	Impl     Interface
	Defaults CallDefaults
	// StrictSchema is HINDSIGHT_API_LLM_STRICT_SCHEMA, used when a request leaves it unset.
	StrictSchema bool
	Permits      *Permits
	Recorder     Recorder
	// Vision is HINDSIGHT_API_LLM_VISION: whether the model reads images, nil to ask Impl.
	Vision *bool
	// Router, when set, is asked before each call.
	Router Router
	chain  *chain
}

// Params resolves a request: per-call values win, then the provider defaults, then 10 retries,
// 1 s initial and 60 s maximum backoff.
func (p *Provider) Params(r Request) CallParams {
	strict := p.StrictSchema
	if r.StrictSchema != nil {
		strict = *r.StrictSchema
	}
	return CallParams{
		Messages:            r.Messages,
		ResponseFormat:      r.ResponseFormat,
		MaxCompletionTokens: r.MaxCompletionTokens,
		Temperature:         r.Temperature,
		Scope:               r.Scope,
		MaxRetries:          resolve(r.MaxRetries, p.Defaults.MaxRetries, DefaultMaxRetries),
		InitialBackoff:      resolve(r.InitialBackoff, p.Defaults.InitialBackoff, DefaultInitialBackoff),
		MaxBackoff:          resolve(r.MaxBackoff, p.Defaults.MaxBackoff, DefaultMaxBackoff),
		SkipValidation:      r.SkipValidation,
		StrictSchema:        strict,
		CacheSystem:         r.CacheSystem,
	}
}

// Call runs one request. Providers with attempt-scoped concurrency take the permits per upstream
// attempt; for the others the permits cover the whole call. A failed call is traced here with
// the usage the provider reported before failing (a provider traces its own successes); the
// result is sanitized.
func (p *Provider) Call(ctx context.Context, r Request) (Result, error) {
	if p.chain != nil {
		return p.chain.call(ctx, r)
	}
	ctx, p, err := p.route(ctx)
	if err != nil {
		return Result{}, err
	}
	if r.Scope == "" {
		r.Scope = "memory"
	}
	start := clock.MonoNow()
	sink := &usageSink{}
	ctx = context.WithValue(ctx, usageKey{}, sink)
	ctx = context.WithValue(ctx, requestParamsKey{}, RequestParams(r))
	res, err := p.call(ctx, r)
	if err != nil {
		if p.Recorder != nil {
			p.Recorder.RecordLLMCall(ctx, CallRecord{
				Provider: p.Name, Model: p.Model, Scope: r.Scope, Messages: r.Messages,
				Usage: sink.get(), Duration: clock.Since(start), Err: err,
			})
		}
		return Result{}, err
	}
	res.Content = SanitizeValue(res.Content)
	return res, nil
}

func (p *Provider) call(ctx context.Context, r Request) (Result, error) {
	params := p.Params(r)
	base := "llm." + p.Name + "." + r.Scope
	if r.ResponseFormat != nil {
		base += "+structured"
	}
	stage.Set(ctx, base+".queued")
	if p.Impl.SupportsAttemptScopedConcurrency() {
		params.AttemptPermits = func(ctx context.Context) (func(), error) { return p.acquire(ctx, r.Scope) }
	} else {
		release, err := p.acquire(ctx, r.Scope)
		if err != nil {
			return Result{}, err
		}
		defer release()
		stage.Set(ctx, base)
	}
	return p.Impl.Call(ctx, params)
}

func (p *Provider) acquire(ctx context.Context, scope string) (func(), error) {
	if p.Permits == nil {
		return func() {}, nil
	}
	return p.Permits.Acquire(ctx, scope)
}

// SupportsVision reports whether images may be sent to the model, nil when unknown. A chain may send a
// call to any member, so one that cannot read them, or one unknown, decides for all.
func (p *Provider) SupportsVision() *bool {
	if p.chain == nil {
		if p.Vision != nil {
			return p.Vision
		}
		if v, ok := p.Impl.(VisionReporter); ok {
			return v.SupportsVision()
		}
		return nil
	}
	known := true
	for _, m := range p.chain.members {
		switch v := m.SupportsVision(); {
		case v == nil:
			known = false
		case !*v:
			return v
		}
	}
	if !known {
		return nil
	}
	return &known
}

// VerifyConnection runs the implementation's startup probe.
func (p *Provider) VerifyConnection(ctx context.Context) error {
	if p.chain != nil {
		return p.chain.verify(ctx)
	}
	return p.Impl.VerifyConnection(ctx)
}

// Cleanup releases what the implementation holds.
func (p *Provider) Cleanup() {
	if p.chain != nil {
		for _, m := range p.chain.members {
			m.Cleanup()
		}
		return
	}
	_ = p.Impl.Cleanup()
}

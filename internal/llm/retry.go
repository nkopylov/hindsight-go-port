package llm

import (
	"math"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

// Fallbacks of a provider built without configured defaults.
const (
	DefaultMaxRetries     = 10
	DefaultInitialBackoff = 1.0
	DefaultMaxBackoff     = 60.0
)

// CallDefaults are an operation's per-request defaults; nil means unset.
type CallDefaults struct {
	Timeout        *float64
	MaxRetries     *int
	InitialBackoff *float64
	MaxBackoff     *float64
}

// OperationDefaults are the resolved CallDefaults of each operation group.
type OperationDefaults struct {
	Default            CallDefaults
	Retain             CallDefaults
	Reflect            CallDefaults
	Consolidation      CallDefaults
	MentalModelRefresh CallDefaults
}

func pick[T any](perOp *T, fallback *T) *T {
	if perOp != nil {
		return perOp
	}
	return fallback
}

// ResolveOperationDefaults applies per-op-else-global to every group. The mental-model refresh
// falls back to reflect's values, except its timeout, which falls back to the global one.
func ResolveOperationDefaults(c *config.StaticConfig) OperationDefaults {
	global := CallDefaults{
		Timeout:        &c.LLMTimeout,
		MaxRetries:     &c.LLMMaxRetries,
		InitialBackoff: &c.LLMInitialBackoff,
		MaxBackoff:     &c.LLMMaxBackoff,
	}
	op := func(t *float64, r *int, ib, mb *float64, fb CallDefaults) CallDefaults {
		return CallDefaults{
			Timeout:        pick(t, fb.Timeout),
			MaxRetries:     pick(r, fb.MaxRetries),
			InitialBackoff: pick(ib, fb.InitialBackoff),
			MaxBackoff:     pick(mb, fb.MaxBackoff),
		}
	}
	reflect := op(c.ReflectLLMTimeout, c.ReflectLLMMaxRetries, c.ReflectLLMInitialBackoff, c.ReflectLLMMaxBackoff, global)
	refresh := op(nil, c.MentalModelRefreshLLMMaxRetries, c.MentalModelRefreshLLMInitialBackoff, c.MentalModelRefreshLLMMaxBackoff, reflect)
	refresh.Timeout = global.Timeout
	if t := c.MentalModelRefreshLLMTimeout; t != nil && *t != 0 {
		refresh.Timeout = t
	}
	return OperationDefaults{
		Default:            global,
		Retain:             op(c.RetainLLMTimeout, c.RetainLLMMaxRetries, c.RetainLLMInitialBackoff, c.RetainLLMMaxBackoff, global),
		Reflect:            reflect,
		Consolidation:      op(c.ConsolidationLLMTimeout, c.ConsolidationLLMMaxRetries, c.ConsolidationLLMInitialBackoff, c.ConsolidationLLMMaxBackoff, global),
		MentalModelRefresh: refresh,
	}
}

// resolve is per-call, else the provider default, else the fallback.
func resolve[T any](perCall, provider *T, fallback T) T {
	if perCall != nil {
		return *perCall
	}
	if provider != nil {
		return *provider
	}
	return fallback
}

var jitterLo, jitterHi = 0.8, 1.2

// JitteredBackoff is min(initial·2^attempt, max) times a uniform draw in [0.8, 1.2), with
// random returning [0, 1) like Python's random.random.
func JitteredBackoff(attempt int, initial, max float64, random func() float64) float64 {
	backoff := math.Min(initial*math.Ldexp(1, attempt), max)
	return backoff * (jitterLo + float64((jitterHi-jitterLo)*random()))
}

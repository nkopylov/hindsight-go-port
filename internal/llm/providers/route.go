package providers

import (
	"context"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// router sends the calls of one provider by the routes of c, nil without any.
func router(c *config.Config, permits *llm.Permits, clk clock.Clock, rec llm.Recorder) llm.Router {
	if c.Routes == nil {
		return nil
	}
	names := fq.Names{Configured: c.Static.DatabaseSchema}
	var mu sync.Mutex
	chosen := map[*config.BankRoute]*llm.Provider{}
	return func(ctx context.Context, p *llm.Provider) (*llm.Provider, *llm.Credentials, error) {
		t := config.LLMTarget{Schema: names.Schema(ctx), Bank: llm.CallBank(ctx), Provider: p.Name, Model: p.Model}
		if tc := llm.TraceContextFrom(ctx); tc != nil {
			t.Operation = tc.Operation
		}
		r, err := c.Routes.Match(t)
		if err != nil || r == nil {
			return nil, nil, err
		}
		creds := &llm.Credentials{APIKey: r.APIKey, Headers: r.Headers}
		if r.LLM == nil {
			return nil, creds, nil
		}
		if r.LLM.APIKey == nil {
			creds.APIKey = nil
		}
		mu.Lock()
		defer mu.Unlock()
		if chosen[r] == nil {
			if chosen[r], err = routed(c, r, p.Defaults).provider(permits, clk, rec); err != nil {
				return nil, nil, err
			}
		}
		return chosen[r], creds, nil
	}
}

// routed is the model a route names. It gets none of the server's credentials: they would bill the server's account,
// or go to the route's endpoint.
func routed(c *config.Config, r *config.BankRoute, d llm.CallDefaults) member {
	own := *c
	s := &own.Static
	s.LLMDefaultHeaders, s.LLMVertexaiServiceAccountKey, s.LLMCodexHome = nil, nil, nil
	m := *r.LLM
	if m.APIKey == nil {
		m.APIKey = r.APIKey
	}
	return extra(&own, m, d)
}

// CheckRoutes refuses a route to a model that cannot be built.
func CheckRoutes(c *config.Config) error {
	if c.Routes == nil {
		return nil
	}
	for i := range c.Routes.Routes {
		if r := &c.Routes.Routes[i]; r.LLM != nil {
			if _, err := routed(c, r, llm.CallDefaults{}).provider(nil, clock.Real{}, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

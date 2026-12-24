package providers

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// router sends the calls of one provider by the routes of c, nil without any.
func router(c *config.Config, permits *llm.Permits, clk clock.Clock, rec llm.Recorder) llm.Router {
	if c.Routes == nil && c.LLMRequest == nil {
		return nil
	}
	names := fq.Names{Configured: c.Static.DatabaseSchema}
	var mu sync.Mutex
	chosen := map[any]*llm.Provider{}
	return func(ctx context.Context, p *llm.Provider) (*llm.Provider, *llm.Credentials, error) {
		t := config.LLMTarget{Schema: names.Schema(ctx), Bank: llm.CallBank(ctx), Provider: p.Name, Model: p.Model}
		if tc := llm.TraceContextFrom(ctx); tc != nil {
			t.Operation = tc.Operation
		}
		r, key, err := route(ctx, c, t)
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
		if chosen[key] == nil {
			made, err := routed(c, r, p.Defaults).provider(permits, clk, rec)
			if err != nil {
				return nil, nil, err
			}
			if len(chosen) >= maxChosen {
				clear(chosen)
			}
			chosen[key] = made
		}
		return chosen[key], creds, nil
	}
}

// maxChosen bounds the models a plugin can keep open.
const maxChosen = 256

// route is how to send a call, nil as the server is configured. Calls with equal keys can share a client.
func route(ctx context.Context, c *config.Config, t config.LLMTarget) (*config.BankRoute, any, error) {
	if c.LLMRequest == nil {
		r, err := c.Routes.Match(t)
		return r, r, err
	}
	target := plugin.LLMTarget{Schema: t.Schema, Provider: t.Provider, Model: t.Model}
	if t.Bank != nil {
		target.Bank = *t.Bank
	}
	if t.Operation != nil {
		target.Operation = *t.Operation
	}
	choice, err := c.LLMRequest.Resolve(ctx, target)
	if err != nil || choice == nil {
		return nil, nil, err
	}
	r := &config.BankRoute{APIKey: optional(choice.APIKey)}
	for k, v := range choice.Headers {
		if strings.ContainsAny(k+v, "\r\n\x00") {
			return nil, nil, fmt.Errorf("the LLM request plugin chose a header %q with a control character", k)
		}
		r.Headers = append(r.Headers, [2]string{k, v})
	}
	if choice.LLM == nil {
		return r, nil, nil
	}
	m := *choice.LLM
	r.LLM = &config.LLMMember{Provider: m.Provider, Model: m.Model, APIKey: optional(m.APIKey), BaseURL: optional(m.BaseURL),
		ReasoningEffort: optional(m.ReasoningEffort)}
	return r, [2]any{m, choice.APIKey}, nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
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

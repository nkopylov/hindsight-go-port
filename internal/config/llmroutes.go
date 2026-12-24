package config

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/obscopes"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	envLLMRequest          = "HINDSIGHT_API_LLM_REQUEST_"
	envLLMRequestExtension = envLLMRequest + "EXTENSION"
	envLLMRoutes           = envLLMRequest + "ROUTES"
)

// bankLLMRouting are the names of Hindsight's bank-llm-routing extension, which is built in here.
var bankLLMRouting = []string{"hindsight_ext_bank_llm_routing:BankLLMRoutingExtension",
	"hindsight_ext_bank_llm_routing.extension:BankLLMRoutingExtension"}

// BankRoutes choose the LLM, or the key, of each model call by its bank and operation.
type BankRoutes struct {
	Routes []BankRoute // tried in order
	// ServerUnmatched sends a call no route matches on the server's own LLM; otherwise it is refused.
	ServerUnmatched bool
}

// BankRoute sends the calls it matches to LLM, and/or with APIKey and Headers. Nil patterns match all.
type BankRoute struct {
	Bank                               string
	Schema, Operation, Provider, Model *string
	LLM                                *LLMMember
	APIKey                             *string
	Headers                            [][2]string
}

// LLMTarget is what a model call is for, and the LLM the server would send it to.
type LLMTarget struct {
	Schema          string
	Bank, Operation *string
	Provider, Model string
}

// LLMRefusedError is a model call that no route allows, or whose key its provider cannot send.
type LLMRefusedError struct{ Msg string }

func (e *LLMRefusedError) Error() string   { return e.Msg }
func (e *LLMRefusedError) PyClass() string { return "LLMRequestRefused" }

// Match is the first route for t, nil for the server's own LLM.
func (r *BankRoutes) Match(t LLMTarget) (*BankRoute, error) {
	for i := range r.Routes {
		ok, err := r.Routes[i].matches(t)
		if err != nil {
			return nil, err
		}
		if ok {
			return &r.Routes[i], nil
		}
	}
	if r.ServerUnmatched {
		return nil, nil
	}
	return nil, &LLMRefusedError{Msg: fmt.Sprintf("No LLM route matches bank %s (schema %s, operation %s); refusing to send the "+
		"call on the server's LLM. Add a route to %s, or set %sUNMATCHED=server.",
		optRepr(t.Bank), pyRepr(t.Schema), optRepr(t.Operation), envLLMRoutes, envLLMRequest)}
}

func (r *BankRoute) matches(t LLMTarget) (bool, error) {
	if t.Bank == nil || r.Schema != nil && *r.Schema != t.Schema || r.Provider != nil && *r.Provider != t.Provider {
		return false, nil
	}
	operation := ""
	if t.Operation != nil {
		operation = *t.Operation
	}
	for _, m := range []struct {
		pattern *string
		value   string
	}{{r.Operation, operation}, {r.Model, t.Model}, {&r.Bank, *t.Bank}} {
		if m.pattern == nil {
			continue
		}
		if ok, err := obscopes.FnmatchCase(m.value, *m.pattern); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func (r *BankRoute) describe() string {
	where := r.Bank
	if r.Schema != nil {
		where = *r.Schema + "/" + where
	}
	if r.Operation != nil {
		where += "[" + *r.Operation + "]"
	}
	if r.Provider != nil || r.Model != nil {
		or := func(p *string) string {
			if p == nil {
				return "*"
			}
			return *p
		}
		where += "@" + or(r.Provider) + "/" + or(r.Model)
	}
	if r.LLM != nil {
		where += " -> " + r.LLM.Provider + "/" + r.LLM.Model
	}
	return where
}

// Log writes the patterns and models of the routes, never a key.
func (r *BankRoutes) Log() {
	if r == nil {
		return
	}
	where := make([]string, len(r.Routes))
	for i := range r.Routes {
		where[i] = r.Routes[i].describe()
	}
	unmatched := "deny"
	if r.ServerUnmatched {
		unmatched = "server"
	}
	slog.Info(fmt.Sprintf("bank-llm-routing: %d route(s) [%s], unmatched banks -> %s", len(where), strings.Join(where, ", "), unmatched))
}

func optRepr(s *string) string {
	if s == nil {
		return "None"
	}
	return pyRepr(*s)
}

// parseBankRoutes reads the settings of the extension; nil when it is not switched on. No error repeats a value of
// the routes: they hold keys.
func parseBankRoutes(environ []string) (*BankRoutes, error) {
	p := newParser(environ)
	if !slices.Contains(bankLLMRouting, p.vars[envLLMRequestExtension]) {
		return nil, nil
	}
	settings := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, envLLMRequest) {
			settings[strings.ToLower(k[len(envLLMRequest):])] = v
		}
	}
	r := &BankRoutes{}
	var err error
	if r.Routes, err = bankRoutes(settings["routes"]); err == nil {
		switch unmatched := pyLower(pyStrip(settings["unmatched"])); unmatched {
		case "deny":
		case "server":
			r.ServerUnmatched = true
		default:
			if settings["unmatched"] != "" {
				err = fmt.Errorf("%sUNMATCHED must be 'deny' or 'server', got %s", envLLMRequest, pyRepr(unmatched))
			}
		}
	}
	if err != nil {
		return nil, &Error{Msg: "Failed to instantiate extension 'BankLLMRoutingExtension': " + err.Error()}
	}
	return r, nil
}

func bankRoutes(raw string) ([]BankRoute, error) {
	if pyStrip(raw) == "" {
		return nil, errors.New(envLLMRoutes + " is required: a JSON list of {bank, llm|api_key} routes")
	}
	v, err := pyjson.LoadsString(raw)
	if de := (*pyjson.DecodeError)(nil); errors.As(err, &de) {
		return nil, fmt.Errorf("%s is not valid JSON (line %d, column %d)", envLLMRoutes, de.Lineno, de.Colno)
	} else if err != nil {
		return nil, errors.New(envLLMRoutes + " is not valid JSON")
	}
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, errors.New(envLLMRoutes + " must be a non-empty JSON list")
	}
	routes := make([]BankRoute, len(list))
	for i, item := range list {
		c := &routeCheck{}
		routes[i] = c.route(item)
		r := &routes[i]
		if len(c.errs) > 0 {
			return nil, fmt.Errorf("%s[%d] is invalid: %s", envLLMRoutes, i, strings.Join(c.errs, "; "))
		}
		if r.LLM == nil && r.APIKey == nil && len(r.Headers) == 0 {
			return nil, fmt.Errorf("%s[%d] sets none of llm, api_key, headers", envLLMRoutes, i)
		}
		if r.APIKey != nil && pyStrip(*r.APIKey) == "" {
			return nil, fmt.Errorf("%s[%d]: LLMRequestOverrides.api_key must be a non-empty string or None", envLLMRoutes, i)
		}
		for _, h := range r.Headers {
			if strings.ContainsAny(h[0]+h[1], "\r\n\x00") {
				return nil, fmt.Errorf("%s[%d]: LLMRequestOverrides header %s contains a control character", envLLMRoutes, i, pyRepr(h[0]))
			}
		}
	}
	return routes, nil
}

// routeCheck reads a route and collects what pydantic says about it, without the values.
type routeCheck struct{ errs []string }

func (c *routeCheck) fail(loc, msg string) { c.errs = append(c.errs, loc+": "+msg) }

func (c *routeCheck) route(v any) (r BankRoute) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		c.fail("route", "Input should be a valid dictionary or instance of Route")
		return r
	}
	if bank := c.text(m, "", "bank", true); bank != nil {
		r.Bank = *bank
	}
	r.Schema, r.Operation = c.text(m, "", "schema", false), c.text(m, "", "operation", false)
	r.Provider, r.Model = c.text(m, "", "provider", false), c.text(m, "", "model", false)
	if v, _ := m.Get("llm"); v != nil {
		r.LLM = c.llm(v)
	}
	r.APIKey = c.text(m, "", "api_key", false)
	if v, set := m.Get("headers"); set {
		headers, ok := v.(*pyjson.OrderedMap)
		if !ok {
			c.fail("headers", "Input should be a valid dictionary")
		} else {
			for name, v := range headers.All() {
				s, ok := v.(string)
				if !ok {
					c.fail("headers."+name, "Input should be a valid string")
				}
				r.Headers = append(r.Headers, [2]string{name, s})
			}
		}
	}
	c.extra(m, "", "bank", "schema", "operation", "provider", "model", "llm", "api_key", "headers")
	return r
}

func (c *routeCheck) llm(v any) *LLMMember {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		c.fail("llm", "Input should be a valid dictionary or instance of RouteLLM")
		return nil
	}
	out := &LLMMember{Env: envLLMRoutes + " "}
	if s := c.text(m, "llm.", "provider", true); s != nil {
		out.Provider = *s
	}
	if s := c.text(m, "llm.", "model", true); s != nil {
		out.Model = *s
	}
	out.BaseURL, out.APIKey = c.text(m, "llm.", "base_url", false), c.text(m, "llm.", "api_key", false)
	c.extra(m, "llm.", "provider", "model", "base_url", "api_key")
	return out
}

func (c *routeCheck) text(m *pyjson.OrderedMap, at, name string, required bool) *string {
	v, set := m.Get(name)
	switch s, ok := v.(string); {
	case !set && required:
		c.fail(at+name, "Field required")
	case v == nil && !required:
	case !ok:
		c.fail(at+name, "Input should be a valid string")
	case s == "":
		c.fail(at+name, "String should have at least 1 character")
	default:
		return &s
	}
	return nil
}

func (c *routeCheck) extra(m *pyjson.OrderedMap, at string, known ...string) {
	for k := range m.All() {
		if !slices.Contains(known, k) {
			c.fail(at+k, "Extra inputs are not permitted")
		}
	}
}

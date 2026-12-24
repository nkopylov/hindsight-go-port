// Package acme has a plugin for every slot.
package acme

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/nkopylov/hindsight-go-port/plugin"
)

func init() {
	plugin.RegisterTenant("acme", func(s plugin.Settings) (plugin.Tenant, error) {
		if s["secret"] == "" {
			return nil, errors.New("HINDSIGHT_API_TENANT_SECRET is required")
		}
		return &tenant{secret: s["secret"]}, nil
	})
	plugin.RegisterLLMRequest("acme", func(s plugin.Settings) (plugin.LLMRequest, error) { return &router{url: s["url"]}, nil })
	plugin.RegisterMemoryDefense("acme", func(plugin.Settings) (plugin.MemoryDefense, error) { return defense{}, nil })
	plugin.RegisterHTTP("acme", func(plugin.Settings) (plugin.HTTP, error) { return &routes{}, nil })
	plugin.RegisterOperationValidator("acme", func(plugin.Settings) (plugin.OperationValidator, error) { return &rules{}, nil })
	plugin.RegisterMCP("acme", func(plugin.Settings) (plugin.MCP, error) { return &tools{}, nil })
}

// tenant trusts a proxy that knows the secret and names the user in a header. It keeps its users in a table.
type tenant struct {
	secret string
	host   plugin.Host
}

func (t *tenant) Start(ctx context.Context, h plugin.Host) error {
	t.host = h
	_, err := h.Database().Exec(ctx, "CREATE SCHEMA IF NOT EXISTS acme; CREATE TABLE IF NOT EXISTS acme.users (name text PRIMARY KEY)")
	return err
}

func (t *tenant) Authenticate(ctx context.Context, r plugin.Request) (plugin.Caller, error) {
	user := r.Headers["x-acme-user"]
	if r.APIKey != t.secret || user == "" {
		return plugin.Caller{}, &plugin.Refusal{Reason: "not from the proxy", Headers: map[string]string{"WWW-Authenticate": `Bearer realm="acme"`}}
	}
	if user == "broken" {
		return plugin.Caller{}, errors.New("the user directory is down")
	}
	_, err := t.host.Database().Exec(ctx, "INSERT INTO acme.users VALUES ($1) ON CONFLICT DO NOTHING", user)
	return plugin.Caller{Schema: "acme_" + user, TenantID: user, Data: plan{trial: user == "bruno"}}, err
}

// plan is what the sign-in tells rules about a user.
type plan struct{ trial bool }

func (t *tenant) Config(_ context.Context, c plugin.Caller) (map[string]any, error) {
	return map[string]any{"retain_mission": "Notes of " + c.TenantID}, nil
}

func (t *tenant) ConfigFields(_ context.Context, c plugin.Caller, _ string) ([]string, error) {
	if c.TenantID == "bruno" {
		return []string{"retain_mission"}, nil
	}
	return nil, nil
}

func (t *tenant) Tenants(ctx context.Context) ([]plugin.TenantSchema, error) {
	rows, err := t.host.Database().Query(ctx, "SELECT name FROM acme.users ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []plugin.TenantSchema
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, plugin.TenantSchema{Schema: "acme_" + name, ID: name})
	}
	return out, rows.Err()
}

// rules keep trial users from recall, mark the memories with who wrote them and count the retains of the background.
type rules struct {
	plugin.AllowAll
	host plugin.Host
}

func (r *rules) Start(ctx context.Context, h plugin.Host) error {
	r.host = h
	_, err := h.Database().Exec(ctx, "CREATE TABLE IF NOT EXISTS acme.retains (name text, operation text, tokens int)")
	return err
}

func (r *rules) ValidateRecall(_ context.Context, q *plugin.RecallRequest) error {
	if p, ok := q.By.Data.(plan); ok && p.trial {
		return &plugin.Rejection{Reason: "recall is not in the trial", Status: http.StatusPaymentRequired}
	}
	return nil
}

func (r *rules) FilterRetainFacts(_ context.Context, q *plugin.RetainFacts) ([]plugin.Review, error) {
	out := make([]plugin.Review, len(q.Facts))
	for i, f := range q.Facts {
		out[i].Tags = append(f.Tags, "by:"+q.By.TenantID)
	}
	return out, nil
}

func (r *rules) OnRetainComplete(ctx context.Context, q *plugin.RetainResult) error {
	_, err := r.host.Database().Exec(ctx, "INSERT INTO acme.retains VALUES ($1, $2, $3)", q.By.TenantID, q.By.OperationID, q.TotalTokens)
	return err
}

func (r *rules) FilterMCPTools(_ context.Context, _ plugin.Actor, _ string, tools []string) ([]string, error) {
	return slices.DeleteFunc(slices.Clone(tools), func(name string) bool { return name == "delete_bank" }), nil
}

// router gives every user a key of their own and one bank another model.
type router struct{ url string }

func (r *router) Resolve(_ context.Context, t plugin.LLMTarget) (*plugin.LLMChoice, error) {
	switch t.Bank {
	case "":
		return nil, nil
	case "forbidden":
		return nil, errors.New("this bank may not use a model")
	case "strong":
		return &plugin.LLMChoice{LLM: &plugin.LLM{Provider: "openai", Model: "acme-strong", APIKey: "k-strong", BaseURL: r.url}}, nil
	}
	return &plugin.LLMChoice{APIKey: "k-" + t.Schema, Headers: map[string]string{"X-Acme-Operation": t.Operation}}, nil
}

// defense refuses what is classified and hides code names.
type defense struct{}

func (defense) Screen(_ context.Context, it plugin.DefenseItem) (plugin.DefenseDecision, error) {
	if len(it.Rules) == 0 || it.Rules[0].On != "acme" {
		return plugin.DefenseDecision{}, errors.New("no rule for acme")
	}
	d := plugin.DefenseDecision{Detector: "acme", Message: "company secret", MatchedTypes: []string{"secret"}}
	switch {
	case strings.Contains(it.Content, "CLASSIFIED"):
		d.Action = plugin.Block
	case strings.Contains(it.Content, "Bluebird"):
		d.Action, d.Content = plugin.Redact, strings.ReplaceAll(it.Content, "Bluebird", "[project]")
	}
	return d, nil
}

type routes struct{ host plugin.Host }

func (r *routes) Start(_ context.Context, h plugin.Host) error { r.host = h; return nil }

func (r *routes) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /banks/{bank}/size", func(w http.ResponseWriter, req *http.Request) {
		in, err := http.NewRequestWithContext(req.Context(), "GET", "http://hindsight/v1/default/banks/"+req.PathValue("bank")+"/stats", nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		in.Header = req.Header.Clone()
		in.Header.Del("Accept-Encoding")
		resp, err := r.host.Client().Do(in)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		var stats struct {
			Nodes int `json:"total_nodes"`
		}
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body)
			return
		}
		_ = json.Unmarshal(body, &stats)
		_, _ = fmt.Fprintf(w, "%d memories", stats.Nodes)
	})
}

func (r *routes) RootRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/acme", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "acme") })
}

type tools struct{ calls atomic.Int64 }

func (t *tools) Tools() []plugin.Tool {
	return []plugin.Tool{{Name: "acme_greet", Description: "Greets a person.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
		Call: func(_ context.Context, c plugin.ToolCall) (string, error) {
			var in struct{ Name string }
			if err := json.Unmarshal(c.Arguments, &in); err != nil || in.Name == "" {
				return "", errors.New("name is missing")
			}
			return fmt.Sprintf("Hello %s, call %d in %s for %s", in.Name, t.calls.Add(1), c.Bank, c.Request.Headers["x-acme-user"]), nil
		}}}
}

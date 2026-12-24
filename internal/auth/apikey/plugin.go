package apikey

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/plugin"
)

const listTimeout = 10 * time.Second

// Plugin is a sign-in compiled into the server.
type Plugin struct {
	plugin.Tenant

	mu   sync.Mutex
	last []Tenant
}

// Request is what a client sent.
type Request struct {
	APIKey  *string
	Headers map[string]string
	MCP     bool
}

func newPlugin(name string, constructor any, settings map[string]string) (*Plugin, error) {
	class := name[strings.LastIndex(name, ":")+1:]
	t, err := constructor.(func(plugin.Settings) (plugin.Tenant, error))(settings)
	if err != nil {
		return nil, &LoadError{Msg: fmt.Sprintf("Failed to instantiate extension '%s': %v", class, err)}
	}
	return &Plugin{Tenant: t}, nil
}

func (p *Plugin) Authenticate(ctx context.Context, apiKey *string) (Caller, error) {
	return p.AuthenticateRequest(ctx, Request{APIKey: apiKey})
}

// AuthenticateRequest is Authenticate with all a plugin may look at.
func (p *Plugin) AuthenticateRequest(ctx context.Context, r Request) (Caller, error) {
	req := plugin.Request{Headers: r.Headers, MCP: r.MCP}
	if r.APIKey != nil {
		req.APIKey = *r.APIKey
	}
	c, err := p.Tenant.Authenticate(ctx, req)
	var refused *plugin.Refusal
	if errors.As(err, &refused) {
		ae := &AuthenticationError{Reason: refused.Reason}
		for k, v := range refused.Headers {
			ae.Headers = append(ae.Headers, [2]string{k, v})
		}
		return Caller{}, ae
	}
	if err == nil && c.Schema == "" {
		err = errors.New("the sign-in plugin accepted a caller without a schema")
	}
	if err != nil {
		return Caller{}, err
	}
	return Caller{Schema: c.Schema, TenantID: c.TenantID, KeyID: c.KeyID, Data: c.Data}, nil
}

// Tenants asks the plugin. While it fails, the tenants it named last stay.
func (p *Plugin) Tenants() []Tenant {
	list, err := p.list(context.Background())
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		slog.Warn(err.Error())
		return p.last
	}
	p.last = list
	return list
}

func (p *Plugin) list(ctx context.Context) ([]Tenant, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	list, err := p.Tenant.Tenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("the sign-in plugin could not list its tenants: %w", err)
	}
	out := make([]Tenant, len(list))
	for i, t := range list {
		out[i] = Tenant{Schema: t.Schema, ID: t.ID}
	}
	return out, nil
}

// List is a.Tenants for work that must not leave one out: a plugin that cannot list them is an error.
func List(ctx context.Context, a Authenticator) ([]Tenant, error) {
	if p, ok := a.(*Plugin); ok {
		return p.list(ctx)
	}
	return a.Tenants(), nil
}

// PassHeaders picks the headers names lists, in lower case, for a plugin. One sent more than once is left out: a proxy may
// add its own before or after the client's, so neither copy can be trusted.
func PassHeaders(h http.Header, names []string) map[string]string {
	var out map[string]string
	for _, n := range names {
		v := h.Values(n)
		if len(v) > 1 {
			slog.Warn(fmt.Sprintf("Header '%s' is in HINDSIGHT_API_EXTENSION_PASSTHROUGH_HEADERS but arrived %d times; "+
				"not forwarding it to extensions (no safe way to choose between the copies)", n, len(v)))
		}
		if len(v) == 1 {
			if out == nil {
				out = map[string]string{}
			}
			out[n] = v[0]
		}
	}
	return out
}

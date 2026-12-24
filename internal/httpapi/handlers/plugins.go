package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	mcpserver "github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

const extPrefix = "/ext"

// pluginRoutes serves the routes of p below /ext, and its root routes elsewhere.
func pluginRoutes(p plugin.HTTP) http.Handler {
	ext, root := http.NewServeMux(), http.NewServeMux()
	p.Routes(ext)
	if r, ok := p.(plugin.RootHTTP); ok {
		r.RootRoutes(root)
	}
	below := http.StripPrefix(extPrefix, known(ext))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, extPrefix+"/") {
			below.ServeHTTP(w, r)
			return
		}
		known(root).ServeHTTP(w, r)
	})
}

// known answers what mux does not serve like the server's own 404.
func known(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" {
			errmap.Write(w, errmap.New(http.StatusNotFound, "Not Found"))
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// pluginTools are the MCP tools of the plugin and what runs them.
func (s *Server) pluginTools() ([]catalog.Tool, mcpserver.ToolFunc, error) {
	if s.d.Plugins == nil || s.d.Plugins.MCP == nil {
		return nil, nil, nil
	}
	tools := s.d.Plugins.MCP.Tools()
	var out []catalog.Tool
	byName := map[string]plugin.Tool{}
	for _, t := range tools {
		if t.Name == "" || t.Call == nil {
			return nil, nil, fmt.Errorf("the MCP plugin has a tool without a name or without Call: %q", t.Name)
		}
		if _, twice := byName[t.Name]; twice || catalog.Known(catalog.Canonical(t.Name)) {
			return nil, nil, fmt.Errorf("the MCP plugin's tool %q has the name of another tool", t.Name)
		}
		schema := t.InputSchema
		if schema == nil {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		var object map[string]any
		if err := json.Unmarshal(schema, &object); err != nil || object["type"] != "object" {
			return nil, nil, fmt.Errorf("the input schema of the MCP plugin's tool %q is not a JSON schema of an object", t.Name)
		}
		raw := pyjson.NewOrderedMap()
		raw.Set("name", t.Name)
		raw.Set("description", t.Description)
		head, err := pyjson.Dumps(raw, pyjson.Options{Separators: &[2]string{",", ":"}})
		if err != nil {
			return nil, nil, err
		}
		out = append(out, catalog.Tool{Name: t.Name, Description: t.Description, InputSchema: schema,
			Raw: slices.Concat([]byte(strings.TrimSuffix(head, "}")), []byte(`,"inputSchema":`), schema, []byte("}"))})
		byName[t.Name] = t
	}
	return out, func(ctx context.Context, c *mcpserver.Call) (*mcpserver.Result, error) {
		req := plugin.Request{MCP: true}
		if c.RC != nil {
			req.Headers = c.RC.Headers
			if c.RC.APIKey != nil {
				req.APIKey = *c.RC.APIKey
			}
		}
		text, err := byName[c.Tool].Call(ctx, plugin.ToolCall{Request: req, Bank: c.Bank, Arguments: c.Arguments})
		if err != nil {
			return nil, err
		}
		return &mcpserver.Result{Text: text}, nil
	}, nil
}

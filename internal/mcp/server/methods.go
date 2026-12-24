package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func (h *Handler) newServer(ep Endpoint) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: h.o.Version}, &mcp.ServerOptions{
		GetSessionID:              h.o.SessionID,
		SupportedProtocolVersions: ProtocolVersions,
		Capabilities: &mcp.ServerCapabilities{
			Prompts:   &mcp.PromptCapabilities{ListChanged: true},
			Resources: &mcp.ResourceCapabilities{ListChanged: true},
			Tools:     &mcp.ToolCapabilities{ListChanged: true},
		},
	})
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return h.traced(func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch method {
			case "initialize":
				return h.initialize(ctx, method, req, next)
			case "tools/list":
				return h.listTools(ctx, ep, req)
			case "tools/call":
				return h.callTool(ctx, ep, req)
			case "prompts/list":
				return listPromptsResult{&mcp.ListPromptsResult{}, []byte(`{"prompts":[]}`)}, nil
			case "resources/list":
				return listResourcesResult{&mcp.ListResourcesResult{}, []byte(`{"resources":[]}`)}, nil
			case "resources/templates/list":
				return listTemplatesResult{&mcp.ListResourceTemplatesResult{}, []byte(`{"resourceTemplates":[]}`)}, nil
			case "prompts/get":
				p, _ := req.GetParams().(*mcp.GetPromptParams)
				name := ""
				if p != nil {
					name = p.Name
				}
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Unknown prompt: " + pyRepr(name)}
			case "resources/read":
				p, _ := req.GetParams().(*mcp.ReadResourceParams)
				uri := ""
				if p != nil {
					uri = p.URI
				}
				data := pyjson.NewOrderedMap()
				data.Set("uri", uri)
				raw, _ := pyjson.Dumps(data, pyjson.Options{Separators: &[2]string{",", ":"}})
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Resource not found: " + pyRepr(uri), Data: json.RawMessage(raw)}
			}
			return next(ctx, method, req)
		})
	})
	return srv
}

const capabilities = `{"logging":{},"prompts":{"listChanged":true},"resources":{"subscribe":false,"listChanged":true},"tools":{"listChanged":true}}`

// initialize refuses params the handshake requires and answers with the reference's bytes; the
// SDK still negotiates the version and records the session.
func (h *Handler) initialize(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if st := h.stateOf(req); st != nil && st.invalidParams {
		return nil, invalidParams()
	}
	res, err := next(ctx, method, req)
	if err != nil {
		return nil, err
	}
	ir, ok := res.(*mcp.InitializeResult)
	if !ok {
		return res, nil
	}
	version, _ := pyjson.Dumps(ir.ProtocolVersion, pyjson.Options{})
	info := pyjson.NewOrderedMap()
	info.Set("name", serverName)
	info.Set("version", h.o.Version)
	infoJSON, _ := pyjson.Dumps(info, pyjson.Options{Separators: &[2]string{",", ":"}})
	raw := `{"protocolVersion":` + version + `,"capabilities":` + capabilities + `,"serverInfo":` + infoJSON
	if text := h.bankInstructions(ctx, req); text != "" {
		b, err := apiresp.Any{V: text}.AppendJSON(nil)
		if err != nil {
			return nil, err
		}
		raw += `,"instructions":` + string(b)
	}
	return initializeResult{ir, []byte(raw + `}`)}, nil
}

// bankInstructions is the bank mcp_server_instructions, stripped, on an endpoint of one bank;
// "" for none. A failed lookup only logs: instructions are guidance, not access.
func (h *Handler) bankInstructions(ctx context.Context, req mcp.Request) string {
	st := h.stateOf(req)
	if st == nil || st.endpoint == Multi || st.bank == "" {
		return ""
	}
	ctx, st = h.requestState(ctx, st.endpoint, req)
	v, err := h.o.Backend.ServerInstructions(ctx, st.rc, st.bank)
	if err != nil {
		slog.WarnContext(ctx, "Could not load MCP server instructions for bank "+pyRepr(st.bank), "error", err)
		return ""
	}
	s, _ := v.(string)
	return pyStrip(s)
}

// requestState is the request's transport state and ctx carrying its tenant schema.
func (h *Handler) requestState(ctx context.Context, ep Endpoint, req mcp.Request) (context.Context, *state) {
	st := h.stateOf(req)
	if st == nil {
		st = &state{endpoint: ep, bank: h.o.DefaultBank, rc: nil}
	}
	if st.schema != nil {
		ctx = fq.WithSchema(ctx, *st.schema)
	}
	return ctx, st
}

// gate is the per-request tool filter: the tools of a feature that is off are hidden, and the
// session bank's mcp_enabled_tools, old names canonicalised, narrows the rest when set.
func (h *Handler) gate(ctx context.Context, st *state) (func(string) bool, error) {
	shown := func(name string) bool {
		return (!h.o.KnowledgeOff || !catalog.KnowledgeTools[name]) && (!h.o.SessionsOff || !catalog.SessionTools[name])
	}
	if st.bank == "" {
		return shown, nil
	}
	enabled, err := h.o.Backend.EnabledTools(ctx, st.rc, st.bank)
	if err != nil {
		return nil, err
	}
	if enabled == nil {
		return shown, nil
	}
	set := catalog.CanonicalSet(enabled)
	return func(name string) bool { return set[name] && shown(name) }, nil
}

func (h *Handler) listTools(ctx context.Context, ep Endpoint, req mcp.Request) (mcp.Result, error) {
	ctx, st := h.requestState(ctx, ep, req)
	tools := h.tools[ep]
	if len(tools) == 0 {
		return listResult{&mcp.ListToolsResult{}, catalog.ListResult(nil)}, nil
	}
	allowed, err := h.gate(ctx, st)
	if err != nil {
		return nil, err
	}
	var out []catalog.Tool
	for _, t := range tools {
		if allowed(t.Name) {
			out = append(out, t)
		}
	}
	return listResult{&mcp.ListToolsResult{}, catalog.ListResult(out)}, nil
}

// registered reports whether the endpoint offers the canonical tool name.
func (h *Handler) registered(ep Endpoint, name string) bool {
	for _, t := range h.tools[ep] {
		if t.Name == name {
			return true
		}
	}
	return false
}

func (h *Handler) callTool(ctx context.Context, ep Endpoint, req mcp.Request) (mcp.Result, error) {
	ctx, st := h.requestState(ctx, ep, req)
	params, _ := req.GetParams().(*mcp.CallToolParamsRaw)
	if params == nil || st.invalidParams {
		return nil, invalidParams()
	}
	args := bytes.TrimSpace(params.Arguments)
	if len(args) == 0 || bytes.Equal(args, []byte("null")) {
		args = []byte("{}")
	}
	c := &Call{Endpoint: ep, Bank: st.bank, Tool: catalog.Canonical(params.Name), CalledAs: params.Name, Arguments: json.RawMessage(args), RC: st.rc}
	res, err := h.audited(ctx, st, c, func(ctx context.Context) (*Result, error) {
		if !h.registered(ep, c.Tool) {
			return nil, &unknownTool{name: c.CalledAs}
		}
		allowed, err := h.gate(ctx, st)
		if err != nil {
			return nil, err
		}
		if !allowed(c.Tool) {
			return nil, &unknownTool{name: c.CalledAs}
		}
		st.span.SetStr("fastmcp.component.key", "tool:"+c.Tool+"@")
		st.span.SetStr("fastmcp.provider.type", "LocalProvider")
		if slices.ContainsFunc(h.o.Extra, func(t catalog.Tool) bool { return t.Name == c.Tool }) {
			return h.o.ExtraTools(ctx, c)
		}
		return h.o.Tools(ctx, c)
	})
	if err != nil {
		failSpan(st.span, err)
		res = &Result{Text: err.Error(), IsError: true}
	}
	return callResult{&mcp.CallToolResult{IsError: res.IsError}, encodeResult(res)}, nil
}

type unknownTool struct{ name string }

func (e *unknownTool) Error() string { return "Unknown tool: " + pyRepr(e.name) }

const invalidParamsText = "Invalid request parameters"

func invalidParams() error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: invalidParamsText, Data: json.RawMessage(`""`)}
}

// encodeResult is the CallToolResult wire object: one text item, isError, then
// structuredContent when the tool returned one.
func encodeResult(r *Result) []byte {
	text, err := pyjson.Dumps(r.Text, pyjson.Options{})
	if err != nil {
		slog.Error(fmt.Sprintf("MCP tool result text: %s", err))
		text = `""`
	}
	var b bytes.Buffer
	b.WriteString(`{"content":[{"text":`)
	b.WriteString(text)
	b.WriteString(`,"type":"text"}],"isError":`)
	if r.IsError {
		b.WriteString("true")
	} else {
		b.WriteString("false")
	}
	if r.Structured != nil {
		b.WriteString(`,"structuredContent":`)
		b.Write(r.Structured)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// listResult and callResult answer a method with bytes built here; the embedded value only
// gives them their Result type.
type listResult struct {
	*mcp.ListToolsResult
	raw []byte
}

func (r listResult) MarshalJSON() ([]byte, error) { return r.raw, nil }

type initializeResult struct {
	*mcp.InitializeResult
	raw []byte
}

func (r initializeResult) MarshalJSON() ([]byte, error) { return r.raw, nil }

type listPromptsResult struct {
	*mcp.ListPromptsResult
	raw []byte
}

func (r listPromptsResult) MarshalJSON() ([]byte, error) { return r.raw, nil }

type listResourcesResult struct {
	*mcp.ListResourcesResult
	raw []byte
}

func (r listResourcesResult) MarshalJSON() ([]byte, error) { return r.raw, nil }

type listTemplatesResult struct {
	*mcp.ListResourceTemplatesResult
	raw []byte
}

func (r listTemplatesResult) MarshalJSON() ([]byte, error) { return r.raw, nil }

type callResult struct {
	*mcp.CallToolResult
	raw []byte
}

func (r callResult) MarshalJSON() ([]byte, error) { return r.raw, nil }

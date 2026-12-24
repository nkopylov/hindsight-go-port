// Package server is the MCP transport: an http.Handler in front of the rest of the API that
// authenticates the caller, picks the multi-bank, single-bank or knowledge-bank endpoint from the
// path, resolves the session bank and hands the request to a go-sdk streamable HTTP server.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

// Endpoint is the MCP server a request reaches.
type Endpoint string

const (
	Multi     Endpoint = Endpoint(catalog.Multi)
	Single    Endpoint = Endpoint(catalog.Single)
	Knowledge Endpoint = Endpoint(catalog.Knowledge)
)

const (
	serverName  = "hindsight-mcp-server"
	stateHeader = "X-Hindsight-Mcp-State"
)

// ProtocolVersions are the versions the initialize handshake negotiates, newest first.
var ProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// Backend is the engine work the transport does before a tool runs.
type Backend interface {
	// AuthenticateMCP checks the caller and returns its tenant schema;
	// an *apikey.AuthenticationError refuses the request with 401.
	AuthenticateMCP(ctx context.Context, rc *engine.RequestContext) (schema string, err error)
	ResolveAlias(ctx context.Context, rc *engine.RequestContext, bankID string) (string, error)
	// EnabledTools is the bank's resolved mcp_enabled_tools, nil for every tool.
	EnabledTools(ctx context.Context, rc *engine.RequestContext, bankID string) ([]string, error)
	// ServerInstructions is the bank's resolved mcp_server_instructions as stored, nil when unset.
	ServerInstructions(ctx context.Context, rc *engine.RequestContext, bankID string) (any, error)
}

// Call is a tools/call the gate let through.
type Call struct {
	Endpoint Endpoint
	// Bank is the session bank, alias already resolved; a multi-bank tool may target another.
	Bank string
	// Tool is the canonical tool name; CalledAs is the name the client sent.
	Tool, CalledAs string
	// Arguments is the arguments object as sent, {} when absent.
	Arguments json.RawMessage
	RC        *engine.RequestContext
}

// Result is a tool's answer. Structured, when set, is the structuredContent object.
type Result struct {
	Text       string
	Structured json.RawMessage
	IsError    bool
}

// ToolFunc runs one tool. An error is a failure the client sees as an isError result with its
// text, and the call is logged with status=error.
type ToolFunc func(ctx context.Context, c *Call) (*Result, error)

// Options configure the handler.
type Options struct {
	// Prefix is the mount point, "/mcp" when empty.
	Prefix string
	// AuthToken is the legacy HINDSIGHT_API_MCP_AUTH_TOKEN; when set it replaces tenant auth.
	AuthToken *string
	// PassHeaders names the headers a sign-in plugin may see.
	PassHeaders []string
	// DefaultBank is HINDSIGHT_MCP_BANK_ID, "default" when empty.
	DefaultBank string
	Stateless   bool
	Catalog     catalog.Options
	// KnowledgeOff and SessionsOff hide the tools of a feature the server has turned off.
	KnowledgeOff, SessionsOff bool
	// Version is serverInfo.version.
	Version string
	Backend Backend
	Tools   ToolFunc
	// Extra are the tools of a plugin, on every endpoint, and ExtraTools runs them.
	Extra      []catalog.Tool
	ExtraTools ToolFunc
	// Audit, when set, logs and audits every tools/call.
	Audit Auditor
	// Next serves every path outside the prefix.
	Next http.Handler
	// SessionID mints session ids, ids.NewHex when nil.
	SessionID func() string
}

// Handler is the MCP transport.
type Handler struct {
	o        Options
	handlers map[Endpoint]http.Handler
	tools    map[Endpoint][]catalog.Tool

	mu     sync.Mutex
	states map[string]*state
}

type state struct {
	endpoint Endpoint
	bank     string
	rc       *engine.RequestContext
	schema   *string
	// invalidParams marks an initialize or tools/call whose params the reference refuses.
	invalidParams bool
	// span is the request's span, nil with tracing off; the SDK's context need not descend from the request's.
	span *tracing.Span
}

// New builds the handler and its three MCP servers.
func New(o Options) *Handler {
	if o.Prefix == "" {
		o.Prefix = "/mcp"
	}
	if o.DefaultBank == "" {
		o.DefaultBank = "default"
	}
	if o.SessionID == nil {
		o.SessionID = ids.NewHex
	}
	h := &Handler{o: o, handlers: map[Endpoint]http.Handler{}, tools: map[Endpoint][]catalog.Tool{}, states: map[string]*state{}}
	for _, ep := range []Endpoint{Multi, Single, Knowledge} {
		h.tools[ep] = catalog.Tools(catalog.Mode(ep), o.Catalog)
		if len(h.tools[ep]) == 0 && o.Catalog.EnabledTools != nil {
			slog.Warn(fmt.Sprintf("MCP enabled-tools allowlist %s matches no built-in tool this endpoint offers; no built-in MCP tools are registered",
				pyStrList(*o.Catalog.EnabledTools)))
		}
		h.tools[ep] = append(h.tools[ep], o.Extra...)
		srv := h.newServer(ep)
		h.handlers[ep] = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
			&mcp.StreamableHTTPOptions{Stateless: o.Stateless})
	}
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path != h.o.Prefix && !strings.HasPrefix(path, h.o.Prefix+"/") {
		if h.o.Next != nil {
			h.o.Next.ServeHTTP(w, r)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	if r.Method == http.MethodGet && r.Header.Get("Mcp-Session-Id") == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
		return
	}
	path = path[len(h.o.Prefix):]
	if path == "" {
		path = "/"
	}

	var token *string
	if v := r.Header.Get("Authorization"); v != "" {
		t := pyStrip(v)
		if after, ok := strings.CutPrefix(v, "Bearer "); ok {
			t = pyStrip(after)
		} else if v == "Bearer" {
			t = ""
		}
		token = &t
	}

	ctx := r.Context()
	headers := apikey.PassHeaders(r.Header, h.o.PassHeaders)
	rc := &engine.RequestContext{MCP: true, Headers: headers}
	var schema *string
	if h.o.AuthToken != nil && *h.o.AuthToken != "" {
		if token == nil || *token == "" {
			writeError(w, "Authorization header required", [][2]string{{"WWW-Authenticate", "Bearer"}})
			return
		}
		if *token != *h.o.AuthToken {
			writeError(w, "Invalid authentication token", [][2]string{{"WWW-Authenticate", `Bearer error="invalid_token"`}})
			return
		}
		rc.MCPAuthenticated = true
	} else {
		s, err := h.o.Backend.AuthenticateMCP(ctx, &engine.RequestContext{APIKey: token, MCP: true, Headers: headers})
		if err != nil {
			var ae *apikey.AuthenticationError
			if errors.As(err, &ae) {
				var extra AuthHeaders
				var hs [][2]string
				if errors.As(err, &extra) {
					hs = extra.AuthHeaders()
				}
				writeError(w, ae.Error(), hs)
				return
			}
			slog.ErrorContext(ctx, fmt.Sprintf("MCP authentication failed: %s", err))
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		schema = &s
		ctx = fq.WithSchema(ctx, s)
	}
	if token != nil && *token != "" {
		rc.APIKey = token
	}

	endpoint, bank, newPath := route(path)
	if bank == "" {
		bank = r.Header.Get("X-Bank-Id")
	}
	if bank == "" {
		bank = h.o.DefaultBank
	}

	aliasRC := &engine.RequestContext{APIKey: token, MCP: true, Headers: headers, MCPAuthenticated: rc.MCPAuthenticated}
	if resolved, err := h.o.Backend.ResolveAlias(ctx, aliasRC, bank); err != nil {
		var ae *apikey.AuthenticationError
		if errors.As(err, &ae) {
			slog.DebugContext(ctx, fmt.Sprintf("Bank alias resolution skipped for %s: not authenticated", pyRepr(bank)))
		} else {
			slog.WarnContext(ctx, fmt.Sprintf("Bank alias resolution failed for %s; using it as-is: %s", pyRepr(bank), err))
		}
	} else {
		bank = resolved
	}

	if newPath != "/" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("Not Found"))
		return
	}

	r2 := r.Clone(ctx)
	r2.URL.Path = newPath
	r2.URL.RawPath = ""
	if accept := r2.Header.Get("Accept"); accept == "" || !strings.Contains(accept, "text/event-stream") {
		r2.Header.Del("Accept")
		r2.Header.Set("Accept", "application/json, text/event-stream")
	}
	msg, ok := h.precheck(w, r2)
	if !ok {
		return
	}

	span := h.startSpan(r2, msg)
	defer span.End()
	key := ids.NewHex()
	h.mu.Lock()
	h.states[key] = &state{endpoint: endpoint, bank: bank, rc: rc, schema: schema, invalidParams: msg.invalidParams, span: span}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.states, key)
		h.mu.Unlock()
	}()
	r2.Header.Set(stateHeader, key)

	rw := &respWriter{ResponseWriter: w, sid: r.Header.Get("Mcp-Session-Id"), method: r.Method}
	h.handlers[endpoint].ServeHTTP(rw, r2)
	rw.finish(msg, span)
}

// route splits a path below the prefix: /kb/{bank}/... is a knowledge bank, /{bank}/... a
// single-bank endpoint, anything else the multi-bank one without a bank. rest is what follows the
// bank, "/" when nothing does.
func route(path string) (endpoint Endpoint, bank, rest string) {
	endpoint, rest = Multi, path
	if parts := strings.SplitN(path, "/", 4); len(parts) >= 3 && parts[1] == "kb" && parts[2] != "" {
		endpoint = Knowledge
		path = "/" + strings.Join(parts[2:], "/")
	}
	if len(path) > 1 {
		first, after, more := strings.Cut(path[1:], "/")
		if first != "" {
			bank = first
			if endpoint != Knowledge {
				endpoint = Single
			}
			rest = "/"
			if more {
				rest = "/" + after
			}
		}
	}
	return endpoint, bank, rest
}

// stateOf is the request state the transport attached to a JSON-RPC request.
func (h *Handler) stateOf(req mcp.Request) *state {
	extra := req.GetExtra()
	if extra == nil || extra.Header == nil {
		return nil
	}
	key := extra.Header.Get(stateHeader)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.states[key]
}

// AuthHeaders is an authentication error that adds response headers to its 401.
type AuthHeaders interface{ AuthHeaders() [][2]string }

func writeError(w http.ResponseWriter, msg string, headers [][2]string) {
	body, _ := pyjson.Dumps(orderedError(msg), pyjson.Options{EnsureASCII: true})
	w.Header().Set("Content-Type", "application/json")
	for _, h := range headers {
		w.Header().Add(h[0], h[1])
	}
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(body))
}

func orderedError(msg string) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("error", msg)
	return m
}

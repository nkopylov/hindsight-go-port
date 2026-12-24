package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/args"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

// startSpan opens the span the reference's MCP library makes for a request; a notification has none.
func (h *Handler) startSpan(r *http.Request, msg message) *tracing.Span {
	if !msg.call || !tracing.Enabled() {
		return nil
	}
	span := tracing.StartMCP(r.Context(), msg.method)
	if !span.Recording() {
		return span
	}
	id := string(msg.id)
	var text string
	if json.Unmarshal(msg.id, &text) == nil {
		id = text
	}
	version := r.Header.Get("Mcp-Protocol-Version")
	switch {
	case version != "":
	case h.o.Stateless:
		version = "2025-03-26"
	default:
		version = ProtocolVersions[0] // until initialize has settled it
	}
	span.SetBool("fastmcp.span.seam", true)
	span.SetStr("mcp.method.name", msg.method)
	span.SetStr("fastmcp.server.name", serverName)
	span.SetStr("mcp.protocol.version", version)
	span.SetStr("jsonrpc.request.id", id)
	span.SetStr("network.transport", "tcp")
	span.SetStr("network.protocol.name", "http")
	span.SetStr("network.protocol.version", strconv.Itoa(r.ProtoMajor)+"."+strconv.Itoa(r.ProtoMinor))
	return span
}

// traced runs a method under the request's span and names the component it asks for.
func (h *Handler) traced(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		st := h.stateOf(req)
		if st == nil || st.span == nil {
			return next(ctx, method, req)
		}
		span := st.span
		ctx = tracing.WithSpan(ctx, span)
		if ss, ok := req.GetSession().(*mcp.ServerSession); ok && !h.o.Stateless {
			if p := ss.InitializeParams(); p != nil && slices.Contains(ProtocolVersions, p.ProtocolVersion) {
				span.SetStr("mcp.protocol.version", p.ProtocolVersion)
			}
		}
		if span.Recording() && !st.invalidParams {
			describeComponent(span, method, req)
		}
		res, err := next(ctx, method, req)
		if err != nil {
			failSpan(span, err)
		}
		return res, err
	}
}

func describeComponent(span *tracing.Span, method string, req mcp.Request) {
	var typ, key string
	switch p := req.GetParams().(type) {
	case *mcp.CallToolParamsRaw:
		typ, key = "tool", p.Name
		span.SetName(method + " " + p.Name)
		span.SetStr("gen_ai.tool.name", p.Name)
		span.SetStr("gen_ai.operation.name", "execute_tool")
	case *mcp.GetPromptParams:
		typ, key = "prompt", p.Name
		span.SetName(method + " " + p.Name)
		span.SetStr("gen_ai.prompt.name", p.Name)
	case *mcp.ReadResourceParams:
		typ, key = "resource", p.URI
		span.SetStr("mcp.resource.uri", p.URI)
	default:
		typ = map[string]string{"tools/list": "tool", "prompts/list": "prompt", "resources/list": "resource",
			"resources/templates/list": "resource_template"}[method]
		if typ == "" {
			return
		}
	}
	span.SetStr("fastmcp.component.type", typ)
	span.SetStr("fastmcp.component.key", key)
	session := req.GetExtra().Header.Get("Mcp-Session-Id")
	if session == "" {
		session = ids.NewUUID().String()
	}
	span.SetStr("mcp.session.id", session)
}

// failSpan records the error a request is answered with, under the class it has in the reference.
func failSpan(span *tracing.Span, err error) {
	if !span.Recording() {
		return
	}
	class, typ := "tool_error", "fastmcp.exceptions.ToolError"
	var rpc *jsonrpc.Error
	var unknown *unknownTool
	var invalid *args.Error
	switch {
	case errors.As(err, &rpc) && rpc.Message == invalidParamsText:
		class, typ = "ValidationError", "pydantic_core._pydantic_core.ValidationError"
	case rpc != nil:
		class, typ = strconv.FormatInt(rpc.Code, 10), "mcp.shared.exceptions.MCPError"
		span.SetStr("rpc.response.status_code", class)
	case errors.As(err, &unknown):
		class, typ = "NotFoundError", "fastmcp.exceptions.NotFoundError"
	case errors.As(err, &invalid):
		class, typ = "ValidationError", "fastmcp.exceptions.ValidationError"
	}
	span.SetStr("error.type", class)
	span.RecordException(typ, err.Error())
	span.SetStatus(tracing.StatusError, err.Error())
}

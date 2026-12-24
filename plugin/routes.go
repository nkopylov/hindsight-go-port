package plugin

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/pluginreg"
)

// HTTP adds routes to the server.
type HTTP interface {
	// Routes adds routes below /ext: "GET /hello" is served as /ext/hello. The server does not sign their callers in;
	// call its API with the caller's own Authorization header to have that done.
	Routes(mux *http.ServeMux)
}

// RootHTTP is an HTTP plugin with routes outside /ext too, such as those below /.well-known. A route of the server's own
// wins over one of the plugin.
type RootHTTP interface {
	RootRoutes(mux *http.ServeMux)
}

// RegisterHTTP adds a plugin for HINDSIGHT_API_HTTP_EXTENSION.
func RegisterHTTP(name string, constructor func(Settings) (HTTP, error)) {
	pluginreg.Add(pluginreg.HTTP, name, constructor)
}

// MCP adds tools to the server's MCP endpoints.
type MCP interface {
	Tools() []Tool
}

// Tool is an MCP tool.
type Tool struct {
	Name, Description string
	// InputSchema is the JSON schema of the arguments, an object; nil takes none.
	InputSchema json.RawMessage
	// Call returns the text of the answer. An error is shown to the client as a failed call.
	Call func(ctx context.Context, c ToolCall) (string, error)
}

// ToolCall is one use of a tool. The caller is signed in.
type ToolCall struct {
	Request Request
	// Bank is the bank of the connection.
	Bank string
	// Arguments is the object the client sent.
	Arguments json.RawMessage
}

// RegisterMCP adds a plugin for HINDSIGHT_API_MCP_EXTENSION.
func RegisterMCP(name string, constructor func(Settings) (MCP, error)) {
	pluginreg.Add(pluginreg.MCP, name, constructor)
}

package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

// message is the JSON-RPC message of a POST body, as far as the transport looks at it.
type message struct {
	call          bool
	id            json.RawMessage
	method        string
	invalidParams bool
}

const (
	missingSession = "Bad Request: Missing session ID"
	envelopeError  = "params._meta must be an object carrying the required 'io.modelcontextprotocol/protocolVersion' " +
		"and 'io.modelcontextprotocol/clientCapabilities' envelope keys"
)

// precheck answers what the reference transport refuses before a session sees the request:
// methods, a missing session id, the Accept and Content-Type headers, bodies that are not one
// JSON-RPC message. A POST body is read here and given back to r; an initialize or tools/call
// with params the reference refuses gets placeholder params and the invalidParams mark.
func (h *Handler) precheck(w http.ResponseWriter, r *http.Request) (message, bool) {
	sid := r.Header.Get("Mcp-Session-Id")
	if h.o.Stateless {
		switch r.Method {
		case http.MethodPost:
		case http.MethodDelete:
			writeJSONRPCError(w, http.StatusMethodNotAllowed, nil, -32600, "Method Not Allowed: Session termination not supported")
			return message{}, false
		default:
			w.Header().Set("Allow", "DELETE, POST")
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, "Method Not Allowed")
			return message{}, false
		}
	} else {
		switch r.Method {
		case http.MethodGet, http.MethodPost:
		case http.MethodDelete:
			if sid == "" {
				writeJSONRPCError(w, http.StatusBadRequest, nil, -32600, missingSession)
				return message{}, false
			}
		default:
			w.Header().Set("Allow", "GET, POST, DELETE")
			writeJSONRPCError(w, http.StatusMethodNotAllowed, nil, -32600, "Method Not Allowed")
			return message{}, false
		}
	}
	if r.Method != http.MethodPost {
		return message{}, true
	}
	if !acceptsJSON(r.Header.Get("Accept")) {
		writeJSONRPCError(w, http.StatusNotAcceptable, nil, -32600, "Not Acceptable: Client must accept both application/json and text/event-stream")
		return message{}, false
	}
	if !jsonContentType(r.Header.Get("Content-Type")) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "Invalid Content-Type header")
		return message{}, false
	}
	if sid != "" {
		w.Header().Set("Mcp-Session-Id", sid)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONRPCError(w, http.StatusBadRequest, nil, -32700, "Parse error: "+err.Error())
		return message{}, false
	}
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		writeJSONRPCError(w, http.StatusBadRequest, nil, -32700, "Parse error: "+parseErrorText(body, err))
		return message{}, false
	}
	msg, problem := readMessage(body)
	if problem != "" {
		writeJSONRPCError(w, http.StatusBadRequest, nil, -32602, "Validation error: "+problem)
		return message{}, false
	}
	w.Header().Del("Mcp-Session-Id")
	if !h.o.Stateless && sid == "" && msg.method != "initialize" {
		writeJSONRPCError(w, http.StatusBadRequest, nil, -32600, missingSession)
		return message{}, false
	}
	if msg.invalidParams {
		body = placeholderParams(body, msg)
	}
	if notFoundMethods[msg.method] {
		body = renameMethod(body)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	return msg, true
}

func parseErrorText(body []byte, err error) string {
	if len(body) == 0 {
		return "EOF while parsing a value at line 1 column 0"
	}
	return err.Error()
}

// readMessage checks the body is one JSON-RPC 2.0 message and, for initialize and tools/call,
// that the params have the types the reference's models require.
func readMessage(body []byte) (message, string) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return message{}, "the body is not a JSON-RPC message object"
	}
	var version string
	if err := json.Unmarshal(m["jsonrpc"], &version); err != nil || version != "2.0" {
		return message{}, `"jsonrpc" must be "2.0"`
	}
	msg := message{id: m["id"]}
	_, hasResult := m["result"]
	_, hasError := m["error"]
	rawMethod, hasMethod := m["method"]
	switch {
	case hasMethod:
		if err := json.Unmarshal(rawMethod, &msg.method); err != nil {
			return message{}, `"method" must be a string`
		}
		msg.call = msg.id != nil
	case msg.id != nil && (hasResult || hasError):
		return msg, ""
	default:
		return message{}, "the message is neither a request, a notification nor a response"
	}
	if !msg.call {
		return msg, ""
	}
	var params map[string]json.RawMessage
	paramsOK := json.Unmarshal(m["params"], &params) == nil && params != nil
	switch msg.method {
	case "initialize":
		msg.invalidParams = !paramsOK || !isString(params["protocolVersion"]) || !isObject(params["capabilities"]) ||
			!implementation(params["clientInfo"])
	case "tools/call":
		args, hasArgs := params["arguments"]
		msg.invalidParams = !paramsOK || !isString(params["name"]) || (hasArgs && !isObject(args) && string(args) != "null")
	}
	return msg, ""
}

func isString(v json.RawMessage) bool {
	var s string
	return v != nil && json.Unmarshal(v, &s) == nil && string(v) != "null"
}

func isObject(v json.RawMessage) bool {
	var m map[string]json.RawMessage
	return v != nil && json.Unmarshal(v, &m) == nil && m != nil
}

func implementation(v json.RawMessage) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(v, &m) == nil && m != nil && isString(m["name"]) && isString(m["version"])
}

// placeholderParams swaps refused params for ones the SDK decodes, so the refusal is answered
// by the method handler as the reference answers it.
func placeholderParams(body []byte, msg message) []byte {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(body, &m)
	switch msg.method {
	case "initialize":
		m["params"] = json.RawMessage(`{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"","version":""}}`)
	case "tools/call":
		m["params"] = json.RawMessage(`{"name":""}`)
	}
	out, _ := json.Marshal(m)
	return out
}

// notFoundMethods are methods the SDK serves and the reference answers "Method not found": they
// reach the SDK under a name it does not know, so finish answers them as unknown methods.
var notFoundMethods = map[string]bool{"completion/complete": true, "server/discover": true}

func renameMethod(body []byte) []byte {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(body, &m)
	m["method"] = json.RawMessage(`"hindsight/method-not-found"`)
	out, _ := json.Marshal(m)
	return out
}

func writeJSONRPCError(w http.ResponseWriter, status int, id json.RawMessage, code int, msg string) {
	if id == nil {
		id = json.RawMessage("null")
	}
	body := `{"jsonrpc":"2.0","id":` + string(id) + `,"error":{"code":` + itoa(code) + `,"message":` + jsonString(msg) + `}}`
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func itoa(n int) string { return strconv.Itoa(n) }

func jsonString(s string) string {
	b, err := pyjson.Dumps(s, pyjson.Options{})
	if err != nil {
		return `""`
	}
	return b
}

// acceptsJSON is the transport's check that the client takes JSON replies: application/json,
// application/* or */* among the media types of the first Accept header.
func acceptsJSON(accept string) bool {
	for part := range strings.SplitSeq(accept, ",") {
		mt := strings.ToLower(strings.TrimSpace(strings.SplitN(strings.TrimSpace(part), ";", 2)[0]))
		if mt == "application/json" || mt == "application/*" || mt == "*/*" {
			return true
		}
	}
	return false
}

func jsonContentType(ct string) bool {
	for part := range strings.SplitSeq(strings.SplitN(ct, ";", 2)[0], ",") {
		if strings.TrimSpace(part) == "application/json" {
			return true
		}
	}
	return false
}

// respWriter adds the headers the reference's transport sends and the SDK does not (the session
// id on every answer of a known session, x-accel-buffering on event streams, a JSON content type
// on 202, 200 for a session DELETE) and holds back the SDK's plain-text errors so finish can
// answer them as the reference does.
type respWriter struct {
	http.ResponseWriter
	sid, method string
	wrote       bool
	held        int
	body        bytes.Buffer
}

func (w *respWriter) WriteHeader(status int) {
	if w.wrote {
		return
	}
	w.wrote = true
	hd := w.Header()
	if status >= 400 && strings.HasPrefix(hd.Get("Content-Type"), "text/plain") {
		w.held = status
		return
	}
	if w.sid != "" && hd.Get("Mcp-Session-Id") == "" && status < 400 {
		hd.Set("Mcp-Session-Id", w.sid)
	}
	if strings.HasPrefix(hd.Get("Content-Type"), "text/event-stream") {
		hd.Set("X-Accel-Buffering", "no")
	}
	if status == http.StatusAccepted && hd.Get("Content-Type") == "" {
		hd.Set("Content-Type", "application/json")
	}
	if status == http.StatusNoContent && w.method == http.MethodDelete {
		hd.Set("Content-Type", "application/json")
		hd.Set("Content-Length", "0")
		status = http.StatusOK
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *respWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.held != 0 {
		return w.body.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *respWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.held != 0 {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *respWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// finish answers a held SDK error: an unknown session, a method the SDK does not know, an
// unsupported protocol version header. Other errors go out as the SDK wrote them.
func (w *respWriter) finish(msg message, span *tracing.Span) {
	if w.held == 0 {
		return
	}
	text := strings.TrimSuffix(w.body.String(), "\n")
	hd := w.Header()
	hd.Del("Content-Length")
	hd.Del("X-Content-Type-Options")
	switch {
	case w.held == http.StatusNotFound && text == "session not found":
		writeJSONRPCError(w.ResponseWriter, http.StatusNotFound, nil, -32600, "Session not found")
	case w.held == http.StatusBadRequest && strings.HasPrefix(text, "JSON RPC not handled") && !msg.call:
		hd.Set("Content-Type", "application/json")
		hd.Set("Mcp-Session-Id", w.sid)
		hd.Set("Content-Length", "0")
		w.ResponseWriter.WriteHeader(http.StatusAccepted)
	case w.held == http.StatusBadRequest && strings.HasPrefix(text, "JSON RPC not handled"):
		failSpan(span, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "Method not found"})
		hd.Set("Content-Type", "text/event-stream")
		hd.Set("Cache-Control", "no-cache, no-transform")
		hd.Set("X-Accel-Buffering", "no")
		hd.Set("Mcp-Session-Id", w.sid)
		w.ResponseWriter.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w.ResponseWriter, "event: message\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":"+string(msg.id)+
			`,"error":{"code":-32601,"message":"Method not found","data":`+jsonString(msg.method)+"}}\r\n\r\n")
	case w.held == http.StatusBadRequest && strings.HasPrefix(text, "Bad Request: Unsupported protocol version"):
		writeJSONRPCError(w.ResponseWriter, http.StatusBadRequest, msg.id, -32602, envelopeError)
	default:
		w.ResponseWriter.WriteHeader(w.held)
		_, _ = w.ResponseWriter.Write(w.body.Bytes())
	}
}

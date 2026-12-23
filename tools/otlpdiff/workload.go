package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	bank = "traced"
	kb   = "traced-docs"
)

var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type side struct {
	name, url string
	session   string // the MCP session id, once the server gave one
}

// send makes one request of the caller's trace number n (0: no trace headers) and returns its status and body.
func (s *side) send(n int, flags, method, path string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, s.url+path, r)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", "otlpdiff/1")
	if n > 0 {
		req.Header.Set("Traceparent", fmt.Sprintf("00-%s-00000000000000aa-%s", traceID(n), flags))
		req.Header.Set("Tracestate", "vendor=a1, other=b2")
	}
	if s.session != "" {
		req.Header.Set("Mcp-Session-Id", s.session)
		req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" && resp.StatusCode == http.StatusOK {
		s.session = id
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

func traceID(n int) string { return fmt.Sprintf("%032x", n) }

type obj map[string]any

func workload(name, url string) error {
	s := &side{name: name, url: url}
	base := "/v1/default/banks/" + bank
	docs := "/v1/default/knowledge-banks"
	steps := []struct {
		trace  int
		flags  string
		method string
		path   string
		body   any
		want   int
	}{
		{0, "", "PUT", base, obj{}, 200},
		{0, "", "POST", docs, obj{"bank_id": kb}, 200},
		{1, "01", "POST", docs + "/" + kb + "/ingest", obj{"async": true, "items": []obj{{"document_id": "manual", "text": "The pump at Mill Road is serviced every March."}}}, 202},
		{0, "", "PATCH", base + "/config", obj{"updates": obj{"knowledge_banks": []string{kb}}}, 200},
		{2, "01", "POST", base + "/memories", obj{"items": []obj{{"content": "Alice moved to Berlin in March and works on the pump at Mill Road.", "document_id": "d1"}}}, 200},
		{3, "03", "POST", base + "/memories", obj{"async": true, "items": []obj{{"content": "Bob repaired the pump with Alice — on Friday.", "document_id": "d2"}}}, 200},
		{0, "", "POST", base + "/memories/", obj{"items": []obj{}}, 307},
		{4, "01", "POST", base + "/memories/recall", obj{"query": "Who works on the pump at Mill Road? " + string(bytes.Repeat([]byte("ü"), 90)), "budget": "low"}, 200},
		{0, "", "POST", base + "/memories/recall?sig=secret&a=b%20c", obj{"query": "Where does Alice live?", "types": []string{"world", "observation"}}, 200},
		{5, "00", "POST", base + "/memories/recall", obj{"query": "not sampled"}, 200},
		{6, "01", "POST", base + "/reflect", obj{"query": "What do we know about the pump?"}, 200},
		{7, "01", "POST", base + "/mental-models", obj{"id": "pump", "name": "Pump", "source_query": "What do we know about the pump?"}, 200},
		{8, "01", "POST", base + "/mental-models/pump/refresh", nil, 200},
		{9, "01", "POST", base + "/mental-models/pump/dry-run-refresh", nil, 200},
		{10, "01", "POST", base + "/memories", obj{"items": []obj{{"content": "This one fails. [[fake-fault:500]]", "document_id": "d3"}}}, 500},
		{11, "01", "POST", base + "/memories/dry-run-extract", obj{"content": "Carol paints the fence."}, 200},
		{12, "01", "POST", base + "/memories/recall", obj{"query": 5}, 422},
		{0, "", "GET", "/nowhere", nil, 404},
		{0, "", "DELETE", base + "/memories/recall", nil, 405},
		{0, "", "GET", "/health", nil, 200},
		{0, "", "GET", "/metrics", nil, 200},
		{0, "", "GET", base + "/stats", nil, 200},
		{13, "01", "POST", "/mcp/" + bank + "/", obj{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": obj{"name": "recall", "arguments": obj{"query": "Where does Alice live?"}}}, 200},
		{14, "01", "POST", docs + "/" + kb + "/search", obj{"query": "pump service"}, 200},
		{16, "01", "PATCH", base + "/memories/{memory}", obj{"text": "Alice moved to Hamburg in March."}, 200},
		{17, "01", "PATCH", base + "/memories/{memory}", obj{"state": "invalidated", "reason": "wrong"}, 200},
		{18, "01", "PATCH", base + "/mental-models/pump", obj{"name": "The pump"}, 200},
		{0, "", "PROPFIND", base + "/stats", nil, 405},
	}
	memory := ""
	for _, st := range steps {
		if strings.Contains(st.path, "{memory}") && memory == "" {
			_, body, err := s.send(0, "", "GET", base+"/memories/list?type=world&q=Alice", nil)
			if err != nil {
				return err
			}
			var list struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"items"`
			}
			if err := json.Unmarshal(body, &list); err != nil || len(list.Items) == 0 {
				return fmt.Errorf("%s: no memory to change: %s", name, body)
			}
			memory = list.Items[0].ID
		}
		st.path = strings.Replace(st.path, "{memory}", memory, 1)
		code, body, err := s.send(st.trace, st.flags, st.method, st.path, st.body)
		if err != nil {
			return err
		}
		if code != st.want {
			fmt.Printf("%s: %s %s: status %d, want %d: %.300s\n", name, st.method, st.path, code, st.want, body)
		}
		if err := s.settle(base, docs+"/"+kb); err != nil {
			return err
		}
	}
	if err := s.mcp(); err != nil {
		return err
	}
	time.Sleep(time.Second) // the model calls are written in batches
	for n := 1; n <= 18; n++ {
		_, body, err := s.send(0, "", "GET", base+"/llm-requests?limit=500&otel_trace_id="+traceID(n), nil)
		if err != nil {
			return err
		}
		var list struct {
			Total int `json:"total"`
		}
		_ = json.Unmarshal(body, &list)
		fmt.Printf("%s: trace %d: %d model calls found by otel_trace_id\n", name, n, list.Total)
	}
	return nil
}

// mcp sends one request of every kind to the MCP endpoint of the bank.
func (s *side) mcp() error {
	meta := obj{"traceparent": "00-" + traceID(99) + "-00000000000000bb-01"}
	for i, m := range []struct {
		method string
		params obj
	}{
		{"initialize", obj{"protocolVersion": "2025-06-18", "capabilities": obj{}, "clientInfo": obj{"name": "otlpdiff", "version": "1"}}},
		{"initialize", obj{}},
		{"ping", nil},
		{"tools/list", nil},
		{"prompts/list", nil},
		{"resources/list", nil},
		{"resources/templates/list", nil},
		{"prompts/get", obj{"name": "nothing"}},
		{"resources/read", obj{"uri": "memory://nothing"}},
		{"logging/setLevel", obj{"level": "info"}},
		{"no/such/method", nil},
		{"completion/complete", obj{"ref": obj{"type": "ref/prompt", "name": "nothing"}, "argument": obj{"name": "a", "value": "b"}}},
		{"tools/call", obj{"name": "nothing", "arguments": obj{}}},
		{"tools/call", obj{"name": "recall", "arguments": obj{"query": obj{}}}},
		{"tools/call", obj{"name": "recall", "arguments": obj{}}},
		{"tools/call", obj{"arguments": obj{}}},
		{"tools/call", obj{"name": "update_knowledge_node", "arguments": obj{"node_id": "none"}}},
		{"tools/call", obj{"name": "get_document", "arguments": obj{"document_id": "none"}}},
		{"tools/call", obj{"name": "get_memory", "arguments": obj{"memory_id": "not-a-uuid"}}},
		{"tools/call", obj{"name": "reflect", "arguments": obj{"query": "Who is Bob?"}, "_meta": meta}},
	} {
		body := obj{"jsonrpc": "2.0", "id": fmt.Sprintf("m%d", i), "method": m.method}
		if m.params != nil {
			body["params"] = m.params
		}
		if _, _, err := s.send(100+i, "01", "POST", "/mcp/"+bank+"/", body); err != nil {
			return err
		}
	}
	_, _, err := s.send(130, "01", "POST", "/mcp/"+bank+"/", obj{"jsonrpc": "2.0", "method": "notifications/initialized"})
	return err
}

// settle waits until no operation of the banks is queued or running.
func (s *side) settle(paths ...string) error {
	idle := 0
	for range 600 {
		busy := false
		for _, p := range paths {
			for _, status := range []string{"pending", "processing"} {
				_, body, err := s.send(15, "00", "GET", p+"/operations?status="+status, nil)
				if err != nil {
					return err
				}
				var list struct {
					Operations []any `json:"operations"`
				}
				_ = json.Unmarshal(body, &list)
				busy = busy || len(list.Operations) > 0
			}
		}
		if idle++; busy {
			idle = 0
		}
		if idle == 3 {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("%s: operations still running after a minute", s.name)
}

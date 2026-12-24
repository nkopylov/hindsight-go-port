//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/reranker"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
)

const mcpOn = "HINDSIGHT_API_MCP_ENABLED=true"

func embeddingsStub(url string) []string {
	return []string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=x", "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=stub",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + url, "HINDSIGHT_API_RERANKER_PROVIDER=rrf"}
}

func (a *dbAPI) request(method, path, body string) (int, map[string]any) {
	a.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	w := a.send(req)
	if _, event, ok := strings.Cut(w.Body.String(), "data: "); ok {
		w.Body.Reset()
		w.Body.WriteString(event)
	}
	return w.Code, a.object(w)
}

func (a *dbAPI) mcp(path, method, params string) map[string]any {
	a.t.Helper()
	st, answer := a.request("POST", path, `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`)
	result, ok := answer["result"].(map[string]any)
	if !ok {
		a.t.Fatalf("%s %s %s: %d %v", path, method, params, st, answer)
	}
	return result
}

func (a *dbAPI) toolNames(path string) []string {
	a.t.Helper()
	var out []string
	for _, name := range values(a.mcp(path, "tools/list", `{}`)["tools"], "name") {
		out = append(out, name.(string))
	}
	return out
}

func (a *dbAPI) tool(path, name string, args map[string]any) (map[string]any, bool) {
	a.t.Helper()
	params, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		a.t.Fatal(err)
	}
	result := a.mcp(path, "tools/call", string(params))
	failed, _ := result["isError"].(bool)
	var out map[string]any
	_ = json.Unmarshal([]byte(result["content"].([]any)[0].(map[string]any)["text"].(string)), &out)
	return out, failed
}

// Upstream test_knowledge_bank_over_mcp.
func TestKnowledgeBankOverMCP(t *testing.T) {
	a, _ := newRealAPI(t, append(embeddingsStub(chatStub(t, func(string) {}).URL), mcpOn, "HINDSIGHT_API_MCP_STATELESS=true")...)
	id, memory, own := a.bank+"-mcp", a.bank+"-m", "/mcp/kb/"+a.bank+"-mcp/"
	a.exec("INSERT INTO "+table("banks")+" (bank_id) VALUES ($1)", memory)
	defer a.exec("DELETE FROM "+table("banks")+" WHERE bank_id = ANY($1)", []string{id, memory})
	call := func(path, name string, args map[string]any) map[string]any {
		t.Helper()
		out, failed := a.tool(path, name, args)
		if failed {
			t.Fatalf("%s %s: %v", path, name, out)
		}
		return out
	}
	hasError := func(name, bank, text string, args map[string]any) {
		t.Helper()
		args["bank_id"] = bank
		if msg, _ := call("/mcp/", name, args)["error"].(string); msg == "" || !strings.Contains(msg, text) {
			t.Errorf("%s of %s: %q", name, bank, msg)
		}
	}
	same(t, "created", call("/mcp/", "create_knowledge_bank", map[string]any{"bank_id": id})["bank_id"], any(id))
	same(t, "ingested", call("/mcp/", "ingest_knowledge_text", map[string]any{"bank_id": id, "document_id": "pw",
		"text": "The vault password is kept in the red box."})["document_ids"], any([]any{"pw"}))
	same(t, "listed", values(call("/mcp/", "list_knowledge_banks", map[string]any{"query": id})["banks"], "bank_id"), []any{id})
	hasError("get_knowledge_bank", "nope", "not found", map[string]any{})
	hasError("get_knowledge_bank", memory, "not found", map[string]any{})
	hasError("recall", id, "knowledge bank", map[string]any{"query": "x"})

	names := a.toolNames(own)
	same(t, "tools", len(names), 8)
	for _, n := range names {
		if !catalog.KnowledgeTools[n] {
			t.Errorf("%s lists %s", own, n)
		}
	}
	// a memory bank named "kb" keeps /mcp/kb/
	for _, path := range []string{"/mcp/" + memory + "/", "/mcp/kb/"} {
		if names := a.toolNames(path); !slices.Contains(names, "recall") || slices.ContainsFunc(names, func(n string) bool { return catalog.KnowledgeTools[n] }) {
			t.Errorf("%s lists %v", path, names)
		}
	}
	same(t, "found", values(call(own, "search_knowledge_bank", map[string]any{"query": "password"})["results"], "document_id"), []any{"pw"})
	doc := call(own, "get_knowledge_document", map[string]any{"document_id": "pw"})
	same(t, "document", []any{doc["status"], values(doc["passages"], "text")}, []any{"ready", []any{"The vault password is kept in the red box."}})
	same(t, "deleted", call(own, "delete_knowledge_document", map[string]any{"document_id": "pw"}), map[string]any{"deleted": true})
	same(t, "left", call(own, "list_knowledge_documents", map[string]any{})["total"], any(0.0))
	if _, failed := a.tool(own, "recall", map[string]any{"query": "x"}); !failed {
		t.Error("recall answers on a knowledge bank's endpoint")
	}
	same(t, "bank deleted", call(own, "delete_knowledge_bank", map[string]any{}), map[string]any{"deleted": true})
}

// Upstream test_an_mcp_search_can_ask_for_the_rerank.
func TestMCPSearchCanAskForTheRerank(t *testing.T) {
	a, _ := newRealAPI(t, append(embeddingsStub(chatStub(t, func(string) {}).URL), mcpOn, "HINDSIGHT_API_MCP_STATELESS=true", "HINDSIGHT_API_KB_ENABLE_RERANKING=false")...)
	reranked := 0
	a.Reranker = scores(func(documents []reranker.Item) []float64 {
		reranked++
		return make([]float64, len(documents))
	})
	a.ingest(map[string]any{"document_id": "faq", "text": "a blue note"}, map[string]any{"document_id": "faq2", "text": "another blue note"})
	for i, args := range []map[string]any{{}, {"enable_reranking": true}, {"enable_reranking": false}} {
		args["query"] = "blue"
		found, failed := a.tool("/mcp/kb/"+a.bank+"/", "search_knowledge_bank", args)
		if list, _ := found["results"].([]any); failed || len(list) != 2 {
			t.Fatalf("%v: %v", args, found)
		}
		same(t, "reranked", reranked, min(i, 1))
	}
}

type scores func(documents []reranker.Item) []float64

func (f scores) Scores(_ context.Context, _ reranker.Item, documents []reranker.Item) ([]float64, error) {
	return f(documents), nil
}

var namedTool = regexp.MustCompile("Call `([^`]+)` now")

// chatStub is a reflect model that searches as told and answers at once; it hands every request to seen.
func chatStub(t *testing.T, seen func(body string)) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			var in struct{ Input []string }
			_ = json.Unmarshal(raw, &in)
			vector := make([]float64, 384)
			vector[0] = 1
			data := make([]any, len(in.Input))
			for i := range data {
				data[i] = map[string]any{"object": "embedding", "index": i, "embedding": vector}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "model": "m"})
			return
		}
		seen(body)
		content := `{"answer":"yes"}`
		m := namedTool.FindAllStringSubmatch(body, -1)
		switch free := strings.Contains(body, `"properties":{"call":`); {
		case free && strings.Contains(body, `"answer_ready"`):
			content = `{"call":{"name":"answer_ready","arguments":{"answer_found":true}}}`
		case free:
			content = `{"call":{"name":"done","arguments":{"answer":"yes"}}}`
		case len(m) > 0 && m[len(m)-1][1] != "done":
			content = `{"query":"red key"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "object": "chat.completion", "model": "gpt-4o", "choices": []any{map[string]any{
			"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": content}}}})
	}))
	t.Cleanup(s.Close)
	return s
}

// Upstream test_reflect_linked_documents.py: a reflect reads the linked knowledge banks and their pictures, a refresh does not.
func TestReflectReadsLinkedKnowledgeBanks(t *testing.T) {
	var asked []string
	stub := chatStub(t, func(body string) { asked = append(asked, body) })
	a, _ := newRealAPI(t, append(embeddingsStub(stub.URL), "HINDSIGHT_API_DATABASE_SCHEMA="+schema, "HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=x",
		"HINDSIGHT_API_LLM_MODEL=gpt-4o", "HINDSIGHT_API_LLM_BASE_URL="+stub.URL)...)
	a.ingest(map[string]any{"document_id": "faq", "text": "Rotate the key monthly.", "tags": []string{"ops"}})
	if err := a.send202(`{"files":[{"document_id":"photo"}]}`, upload{"red.png", "image/png", picture(255, 0, 0)}); err != nil {
		t.Fatal(err)
	}
	memory := a.bank + "-m"
	bank := "/v1/default/banks/" + memory
	defer a.exec("DELETE FROM "+table("banks")+" WHERE bank_id = $1", memory)
	ok := func(method, path, body string) {
		t.Helper()
		if st, answer := a.request(method, bank+path, body); st >= 300 {
			t.Fatalf("%s %s: %d %v", method, path, st, answer)
		}
	}
	// check runs a request and looks for the documents, the untagged picture and the tagged text in what the model read.
	check := func(what, path, body string, documents, photo, faq bool) {
		t.Helper()
		asked = nil
		ok("POST", path, body)
		all := strings.Join(asked, "\n")
		if len(asked) < 2 {
			t.Fatalf("%s: %d model calls", what, len(asked))
		}
		same(t, what, []bool{strings.Contains(all, "documents_note"), strings.Contains(all, "data:image/png;base64,"), strings.Contains(all, "Rotate the key")},
			[]bool{documents, photo, faq})
	}
	ok("PUT", "", `{}`)
	check("nothing linked", "/reflect", `{"query":"red key"}`, false, false, false)
	ok("PATCH", "/config", `{"updates":{"knowledge_banks":["`+a.bank+`"]}}`)
	check("linked", "/reflect", `{"query":"red key"}`, true, true, true)
	check("tags", "/reflect", `{"query":"red key","tags":["ops"],"tags_match":"any_strict"}`, true, false, true)
	ok("PATCH", "/config", `{"updates":{"reflect_kb_search_media_types":["image"]}}`)
	check("media types", "/reflect", `{"query":"red key"}`, true, true, false)
	a.exec("INSERT INTO "+schema+`.memory_units (bank_id, text, event_date, fact_type, embedding) VALUES ($1, 'x', now(), 'world', array_fill(0.1, ARRAY[384])::vector)`, memory)
	ok("POST", "/mental-models", `{"id":"page","name":"Keys","source_query":"red key"}`)
	check("refresh", "/mental-models/page/dry-run-refresh", `{}`, false, false, false)
}

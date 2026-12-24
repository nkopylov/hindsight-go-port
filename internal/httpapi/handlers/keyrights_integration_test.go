//go:build integration

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
)

// limitedAnswers is what a key limited to user:dan gets from every route when it names what belongs to Kate. A route
// that is missing here fails the test: a new one must decide what such a key may do.
var limitedAnswers = map[int][]string{
	200: {"openapi", "swagger_ui_html", "swagger_ui_redirect", "redoc_html", "health_endpoint", "readiness_endpoint",
		"liveness_endpoint", "version_endpoint", "metrics_endpoint", "api_get_bank_template_schema",
		// The bank's settings, which hold no memories.
		"api_list_banks", "api_get_bank_config", "api_list_bank_aliases", "api_preview_prompt",
		"api_create_or_update_bank", "api_update_bank",
		// Narrowed to what the key reads.
		"api_graph", "api_list", "api_get_memories", "api_recall", "api_memories_timeseries",
		"api_stats_summary", "api_list_entities", "api_entity_graph", "api_get_observation_tree", "api_list_mental_models",
		"api_search_mental_models", "api_page_tree", "api_export_pages", "api_search_pages", "api_list_directives",
		"api_list_documents", "api_list_tags", "api_list_observation_scopes", "api_preview_consolidation_strategies",
		"api_get_operation_status", "api_invalidate_memories", "api_dry_run_extract"},
	403: {"create_bank", "list_banks", "get_bank", "delete_bank", "get_bank_config", "update_bank_config", "reset_bank_config",
		"get_timeseries", "ingest_files", "ingest_texts", "list_documents", "get_file", "get_passage_media", "get_document",
		"delete_document", "list_operations", "get_operation", "cancel_operation", "retry_operation", "delete_operation",
		"list_tags", "search", "api_stats", "api_append_session", "api_list_sessions", "api_search_sessions",
		"api_session_activity", "api_get_session", "api_list_session_turns", "api_update_session", "api_delete_session",
		"api_delete_documents", "api_list_operations", "api_cancel_operation", "api_retry_operation", "api_delete_operation",
		"api_create_bank_alias", "api_set_bank_alias_primary",
		"api_delete_bank_alias", "api_delete_bank", "api_import_bank_template", "api_export_bank_template",
		"api_export_documents", "api_import_documents", "api_bank_transfer_export", "api_bank_transfer_import",
		"api_clone_bank", "api_download_file", "api_clear_observations", "api_recover_consolidation", "api_update_bank_config",
		"api_reset_bank_config", "api_trigger_consolidation", "api_create_webhook", "api_list_webhooks", "api_delete_webhook",
		"api_update_webhook", "api_list_webhook_deliveries", "api_retain", "api_file_retain", "api_clear_bank_memories",
		"api_list_audit_logs", "api_audit_log_stats", "api_get_audit_log", "api_list_llm_requests", "api_llm_request_stats",
		"api_get_llm_request", "api_create_mental_model", "api_create_page", "api_create_directive"},
	404: {"api_get_memory", "api_update_memory", "api_get_observation_history", "api_clear_memory_observations", "api_get_entity",
		"api_get_mental_model", "api_get_mental_model_history", "api_refresh_mental_model", "api_dry_run_refresh_mental_model",
		"api_clear_mental_model", "api_update_mental_model", "api_delete_mental_model", "api_create_page_folder", "api_get_page",
		"api_update_page_node", "api_delete_page_node", "api_get_directive", "api_update_directive", "api_delete_directive",
		"api_list_document_chunks", "api_get_document_history", "api_reprocess_document", "api_get_document", "api_get_chunk",
		"api_update_document", "api_delete_document", "api_get_bank_attachment", "api_bank_llm_health"},
	// The stub model gives reflect no answer; what it was shown is checked below.
	500: {"api_reflect"},
	410: {"api_get_bank_profile", "api_update_bank_disposition", "api_add_bank_background", "api_regenerate_entity_observations", "api_export_documents_removed"},
}

// mark is in everything of the bank that Dan's key may not read.
const mark = "interviewing"

// routeStory is a server with a bank of Kate's and Dan's, and a request for each route that names what is Kate's.
type routeStory struct {
	*attachmentRig
	do      func(key, method, path, contentType string, body []byte) (int, string)
	request func(route httpapi.Route) (path, contentType string, body []byte)
}

func newRouteStory(t *testing.T) *routeStory {
	r := newAttachmentRig(t, "HINDSIGHT_API_RETAIN_EXTRACTION_MODE=chunks", "HINDSIGHT_API_AUDIT_LOG_ENABLED=true", "HINDSIGHT_API_ENABLE_KB=true",
		"HINDSIGHT_API_LLM_TRACE_ENABLED=true", "HINDSIGHT_API_TENANT_EXTENSION=hindsight_go_port:KeyRights",
		`HINDSIGHT_API_TENANT_KEYS=[{"key":"admin"},{"key":"dan","read":["user:dan"],"write":["user:dan"]}]`)
	do := func(key, method, path, contentType string, body []byte) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, r.base+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", contentType)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}
	const bank = "/v1/default/banks/att_it"
	admin := func(method, path string, body any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(body)
		code, out := do("admin", method, bank+path, "application/json", b)
		if code >= 300 {
			t.Fatalf("%s %s as admin: %d %s", method, path, code, out)
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(out), &m)
		return m
	}
	type m = map[string]any
	kate, dan := []string{"user:kate"}, []string{"user:dan"}
	do("admin", "DELETE", bank, "", nil)
	t.Cleanup(func() {
		req, _ := http.NewRequest("DELETE", r.base+bank, nil)
		req.Header.Set("Authorization", "Bearer admin")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	})
	admin("POST", "/memories", m{"items": []any{
		m{"document_id": "kate", "tags": kate, "content": []any{m{"type": "text", "text": "Kate is " + mark + " elsewhere."}, picture("kates")}},
		m{"document_id": "dan", "tags": dan, "content": []any{m{"type": "text", "text": "Dan deploys on Friday."}, picture("dans")}},
		m{"document_id": "all", "content": "Everybody is " + mark + " somewhere."}}})
	model := admin("POST", "/mental-models", m{"id": "kates", "name": "Kates", "source_query": mark, "tags": kate})
	folder := admin("POST", "/pages/folders", m{"name": "Folder " + mark})["id"].(string)
	page := admin("POST", "/pages", m{"name": "Page " + mark, "source_query": mark, "tags": kate, "parent_id": folder})
	directive := admin("POST", "/directives", m{"name": "Only Kate " + mark, "content": mark, "tags": kate})["id"].(string)
	pageID, _ := page["page_id"].(string)
	if pageID == "" {
		pageID, _ = page["id"].(string)
	}
	var memory string
	for _, u := range admin("GET", "/memories/list", nil)["items"].([]any) {
		if u.(m)["document_id"] == "kate" {
			memory = u.(m)["id"].(string)
		}
	}
	chunk := admin("GET", "/documents/kate/chunks", nil)["items"].([]any)[0].(m)["chunk_id"].(string)
	operation, _ := model["operation_id"].(string)
	const unknown = "00000000-0000-4000-8000-000000000000"
	params := map[string]string{"bank_id": "att_it", "memory_id": memory, "mental_model_id": "kates", "page_id": pageID, "node_id": pageID,
		"directive_id": directive, "document_id": "kate", "chunk_id": chunk, "operation_id": operation, "attachment_id": attachmentID("kates"),
		"entity_id": unknown, "webhook_id": unknown, "log_id": unknown, "request_id": unknown, "session_id": "s", "alias": "nick",
		"index": "0", "key": "banks/att_it/files/x"}
	bodies := map[string]any{
		"create_bank": m{"bank_id": "kb"}, "update_bank_config": m{"updates": m{}}, "ingest_texts": m{"items": []any{m{"document_id": "x", "text": "x"}}},
		"search": m{"query": mark}, "api_dry_run_extract": m{"content": "x"}, "api_preview_prompt": m{"operation": "retain"},
		"api_create_or_update_bank": m{}, "api_update_bank": m{}, "api_get_memories": m{"ids": []string{memory}}, "api_invalidate_memories": m{"memory_ids": []string{memory}}, "api_update_memory": m{"text": "x"},
		"api_recall":              m{"query": "who", "include": m{"chunks": m{}, "entities": m{}, "source_facts": m{}}, "trace": true},
		"api_reflect":             m{"query": "Who is it?", "include": m{"facts": m{}, "tool_calls": m{"output": true}}},
		"api_create_mental_model": m{"name": "x", "source_query": "x", "tags": kate}, "api_update_mental_model": m{"name": "x"},
		"api_create_page_folder": m{"name": "x", "parent_id": folder}, "api_create_page": m{"name": "x", "source_query": "x", "tags": kate},
		"api_update_page_node": m{"name": "x"}, "api_create_directive": m{"name": "x", "content": "x", "tags": kate}, "api_update_directive": m{"name": "x"},
		"api_append_session": m{"messages": []any{m{"id": "1", "role": "user", "content": "x"}}}, "api_update_session": m{"thoughts": true},
		"api_update_document": m{"tags": dan}, "api_delete_documents": m{"document_ids": []string{"kate"}},
		"api_update_bank_disposition": m{"disposition": m{"skepticism": 3, "literalism": 3, "empathy": 3}}, "api_add_bank_background": m{"content": "x"},
		"api_create_bank_alias": m{"alias": "x"}, "api_set_bank_alias_primary": m{"primary": true}, "api_import_bank_template": m{"version": "1"},
		"api_preview_consolidation_strategies": m{"strategies": []any{m{"name": "a"}}}, "api_update_bank_config": m{"updates": m{"retain_mission": "x"}},
		"api_create_webhook": m{"url": "https://example.com/x", "event_types": []string{"retain.completed"}}, "api_update_webhook": m{"enabled": false},
		"api_retain": m{"items": []any{m{"content": "x", "tags": dan, "document_id": "kate"}}},
	}
	forms := map[string][2]string{"ingest_files": {"files", "request"}, "api_file_retain": {"files", "request"}, "api_import_documents": {"file", ""},
		"api_bank_transfer_import": {"file", ""}}
	queries := map[string]string{"api_search_mental_models": "?q=" + mark, "api_search_pages": "?q=" + mark, "api_search_sessions": "?q=x",
		"api_stats_summary": "?start_date=" + time.Now().AddDate(0, 0, -300).UTC().Format(time.DateOnly) + "&end_date=" + time.Now().AddDate(0, 0, 1).UTC().Format(time.DateOnly), "api_clone_bank": "?target_bank_id=x",
		"api_get_operation_status": "?include_payload=true", "api_list_mental_models": "?detail=full"}
	param := regexp.MustCompile(`\{(\w+)(:path)?\}`)
	request := func(route httpapi.Route) (string, string, []byte) {
		path := param.ReplaceAllStringFunc(route.Path, func(p string) string {
			v, ok := params[param.FindStringSubmatch(p)[1]]
			if !ok {
				t.Fatalf("%s: no value for %s", route.Path, p)
			}
			return v
		}) + queries[route.Name]
		contentType, body := "application/json", []byte(nil)
		if b, ok := bodies[route.Name]; ok {
			body, _ = json.Marshal(b)
		} else if f, ok := forms[route.Name]; ok {
			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			part, _ := w.CreateFormFile(f[0], "x.txt")
			_, _ = part.Write([]byte("x"))
			if f[1] != "" {
				_ = w.WriteField(f[1], `{"files_metadata":[{"tags":["user:kate"],"document_id":"x"}]}`)
			}
			_ = w.Close()
			contentType, body = w.FormDataContentType(), buf.Bytes()
		}
		return path, contentType, body
	}
	return &routeStory{r, do, request}
}

func TestLimitedKeyOnEveryRoute(t *testing.T) {
	r := newRouteStory(t)
	do := r.do
	const bank = "/v1/default/banks/att_it"
	rows := func() (out string) {
		t.Helper()
		c, err := r.pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		for _, table := range []string{"memory_units", "documents", "mental_models", "knowledge_pages", "directives", "attachments"} {
			var sum string
			if err := c.QueryRow(t.Context(), "SELECT count(*) || md5(string_agg(q::text, '|' ORDER BY q::text)) FROM "+webhookTenant+"."+table+
				" q WHERE bank_id = 'att_it' AND q::text !~ 'user:dan'").Scan(&sum); err != nil {
				t.Fatal(err)
			}
			out += table + " " + sum + "\n"
		}
		return out
	}
	before := rows()
	r.mu.Lock()
	r.chats = nil
	r.mu.Unlock()
	seen := map[string]bool{}
	for _, route := range httpapi.Routes {
		seen[route.Name] = true
		path, contentType, body := r.request(route)
		code, out := do("dan", route.Methods[0], path, contentType, body)
		if !slices.Contains(limitedAnswers[code], route.Name) {
			t.Errorf("%s %s (%s): %d %.300s", route.Methods[0], path, route.Name, code, out)
		}
		if i := strings.Index(out, mark); i >= 0 {
			t.Errorf("%s %s shows what the key may not read: %.300s", route.Methods[0], path, out[max(0, i-100):])
		}
	}
	for code, names := range limitedAnswers {
		for _, n := range names {
			if !seen[n] {
				t.Errorf("limitedAnswers[%d] names %s, which is no route", code, n)
			}
		}
	}
	r.mu.Lock()
	if len(r.chats) == 0 || strings.Contains(strings.Join(r.chats, "\n"), mark) {
		t.Errorf("reflect showed the model what the key may not read, or nothing at all: %d prompts", len(r.chats))
	}
	r.mu.Unlock()
	if after := rows(); after != before {
		t.Errorf("a limited key changed what it may not write:\n%s\nbecame\n%s", before, after)
	}
	if code, _ := do("dan", "GET", bank+"/attachments/"+attachmentID("dans"), "", nil); code != 200 {
		t.Errorf("own attachment: %d", code)
	}
	if code, _ := do("", "GET", bank+"/documents", "", nil); code != 401 {
		t.Errorf("without a key: %d", code)
	}
}

// A tag that lands between the first check and the row lock must not be dropped by a key that may not write it.
func TestLimitedKeyLosesTheRaceForATag(t *testing.T) {
	r := newAttachmentRig(t, "HINDSIGHT_API_RETAIN_EXTRACTION_MODE=chunks", "HINDSIGHT_API_TENANT_EXTENSION=hindsight_go_port:KeyRights",
		`HINDSIGHT_API_TENANT_KEYS=[{"key":"dan","read":["user:dan"],"write":["user:dan"]}]`)
	send := func(method, path, body string) (int, string) {
		req, err := http.NewRequest(method, r.base+"/v1/default/banks/race_it"+path, strings.NewReader(body))
		if err != nil {
			return 0, err.Error()
		}
		req.Header.Set("Authorization", "Bearer dan")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer func() { _ = resp.Body.Close() }()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}
	ctx := t.Context()
	c, err := r.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	docs := webhookTenant + ".documents WHERE bank_id = 'race_it'"
	for _, change := range []string{`{"tags":["user:dan"]}`, `{"remove_tags":["kind:rule"]}`} {
		if _, err := c.Exec(ctx, "DELETE FROM "+docs); err != nil {
			t.Fatal(err)
		}
		if code, out := send("POST", "/memories", `{"items":[{"content":"Dan deploys.","document_id":"d","tags":["user:dan"]}]}`); code != 200 {
			t.Fatalf("retain: %d %s", code, out)
		}
		type answer struct {
			code int
			out  string
		}
		got := make(chan answer, 1)
		err := c.Transaction(ctx, func(ctx context.Context) error {
			if _, err := c.Exec(ctx, "UPDATE "+webhookTenant+".documents SET tags = '{user:dan,kind:rule}' WHERE bank_id = 'race_it'"); err != nil {
				return err
			}
			go func() {
				code, out := send("PATCH", "/documents/d", change)
				got <- answer{code, out}
			}()
			for range 500 {
				var waiting bool
				if err := c.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')").Scan(&waiting); err != nil {
					return err
				}
				if waiting {
					return nil
				}
				time.Sleep(10 * time.Millisecond)
			}
			return errors.New("the update never waited for the row")
		})
		if err != nil {
			t.Fatal(err)
		}
		if a := <-got; a.code != 403 || !strings.Contains(a.out, "kind:rule") {
			t.Errorf("%s: %d %s", change, a.code, a.out)
		}
		var tags []string
		if err := c.QueryRow(ctx, "SELECT tags FROM "+docs).Scan(&tags); err != nil || !slices.Contains(tags, "kind:rule") {
			t.Errorf("%s: the document has the tags %v, %v", change, tags, err)
		}
	}
}

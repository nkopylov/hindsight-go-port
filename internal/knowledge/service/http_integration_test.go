//go:build integration

package service_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	dbschema "github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type dbAPI struct {
	*api
	pool *pool.Pool
	bank string
}

func newDBAPI(t *testing.T, env ...string) *dbAPI {
	t.Helper()
	return newDBAPIWith(t, func(*dbAPI) {}, env...)
}

func newDBAPIWith(t *testing.T, change func(*dbAPI), env ...string) *dbAPI {
	t.Helper()
	url := dbtest.URL(t)
	ctx := fq.WithSchema(context.Background(), schema)
	if _, err := dbschema.Startup(ctx, url, dbschema.Options{Schemas: []string{schema}, Configured: schema, Dim: 384, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=none"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(context.Background(), pool.OptionsFromConfig(&cfg.Static, url, "kb-it"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	a := &dbAPI{api: newAPI(t, p, env...), pool: p, bank: "kb-" + ids.NewUUID().String()[:8]}
	change(a)
	a.ok("POST", "", `{"bank_id":"`+a.bank+`"}`)
	t.Cleanup(func() {
		a.exec("DELETE FROM "+table("async_operations")+" WHERE bank_id = $1", a.bank)
		a.exec("DELETE FROM "+table("banks")+" WHERE bank_id = $1", a.bank)
	})
	return a
}

func table(name string) string { return fq.TableExplicit(name, schema) }

func (a *dbAPI) exec(sql string, args ...any) {
	a.t.Helper()
	c, err := a.pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		a.t.Fatal(err)
	}
}

func (a *dbAPI) column(sql string, args ...any) []string {
	a.t.Helper()
	c, err := a.pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(context.Background(), sql, args...)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		a.t.Fatal(err)
	}
	return out
}

func (a *dbAPI) ok(method, path, body string) map[string]any {
	a.t.Helper()
	st, answer := a.do(method, path, body)
	if st != 200 && st != 202 {
		a.t.Fatalf("%s %s: %d %v", method, path, st, answer)
	}
	return answer
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %#v\nwant %#v", what, got, want)
	}
}

func pick(m map[string]any, keys ...string) []any {
	out := make([]any, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

// Upstream test_a_new_bank_starts_empty_and_creating_it_again_returns_it_unchanged and test_bank_lifecycle_and_separation_from_memory_banks.
func TestBankLifecycle(t *testing.T) {
	a := newDBAPI(t)
	fresh := a.ok("GET", "/"+a.bank, "")
	same(t, "new bank", pick(fresh, "bank_id", "document_count", "failed_count"), []any{a.bank, 0.0, 0.0})
	same(t, "media types", fresh["documents_by_media_type"], map[string]any{})
	if fresh["created_at"] == nil {
		t.Error("no created_at")
	}
	a.ok("POST", "/"+a.bank+"/ingest", `{"items":[{"document_id":"a","text":"red"}]}`)
	again := a.ok("POST", "", `{"bank_id":"`+a.bank+`"}`)
	same(t, "created again", pick(again, "created_at", "document_count"), []any{fresh["created_at"], 1.0})
	same(t, "kind", a.column("SELECT kind FROM "+table("banks")+" WHERE bank_id = $1", a.bank), []string{"knowledge"})

	list := a.ok("GET", "?q="+strings.ToUpper(a.bank)+"&limit=5", "")
	same(t, "listed", pick(list, "total", "limit", "offset"), []any{1.0, 5.0, 0.0})
	same(t, "listed bank", list["banks"].([]any)[0], any(again))
	same(t, "limit 0", a.ok("GET", "?limit=0", "")["banks"], []any{})

	a.refused("POST", "", `{"bank_id":"_reserved"}`, 400, "reserved")
	a.refused("GET", "/_reserved", "", 404, "not found")
	memory := a.bank + "-m"
	a.exec("INSERT INTO "+table("banks")+" (bank_id) VALUES ($1)", memory)
	defer a.exec("DELETE FROM "+table("banks")+" WHERE bank_id = $1", memory)
	a.refused("POST", "", `{"bank_id":"`+memory+`"}`, 409, "memory bank")
	a.refused("GET", "/"+memory, "", 404, "not found")
	a.refused("DELETE", "/"+memory, "", 404, "not found")
	same(t, "memory bank listed", a.ok("GET", "?q="+memory, "")["total"], 0.0)

	same(t, "delete", a.ok("DELETE", "/"+a.bank, ""), map[string]any{"deleted": true})
	for _, path := range []string{"", "/documents", "/documents/a", "/tags", "/stats/timeseries", "/operations", "/config"} {
		a.refused("GET", "/"+a.bank+path, "", 404, "not found")
	}
	a.Missing()
	a.refused("POST", "/"+a.bank+"/search", `{"query":"red"}`, 404, "not found")
	a.refused("POST", "/"+a.bank+"/ingest", `{"items":[{"text":"red"}]}`, 404, "not found")
	a.refused("DELETE", "/"+a.bank, "", 404, "not found")
	same(t, "files after the delete", len(a.Files()), 0)
}

func TestBankConfig(t *testing.T) {
	a := newDBAPI(t)
	path := "/" + a.bank + "/config"
	start := a.ok("GET", path, "")
	same(t, "overrides", start["overrides"], map[string]any{})
	same(t, "default", start["config"].(map[string]any)["text_passage_tokens"], 512.0)
	got := a.ok("PATCH", path, `{"updates":{"text_passage_tokens":64}}`)
	same(t, "overrides after a patch", got["overrides"], map[string]any{"text_passage_tokens": 64.0})
	same(t, "read back", a.ok("GET", path, ""), got)
	same(t, "stored", a.column("SELECT config->>'kb_text_passage_tokens' FROM "+table("banks")+" WHERE bank_id = $1", a.bank), []string{"64"})
	a.refused("PATCH", path, `{"updates":{"text_passage_tokens":1}}`, 400, "text_passage_tokens")
	same(t, "null clears", a.ok("PATCH", path, `{"updates":{"text_passage_tokens":null}}`), start)
	a.ok("PATCH", path, `{"updates":{"text_passage_tokens":64}}`)
	same(t, "reset", a.ok("DELETE", path, ""), start)
}

func TestTextIngest(t *testing.T) {
	a := newDBAPI(t)
	docs := "/" + a.bank + "/documents/"
	ingest := func(body string) map[string]any { return a.ok("POST", "/"+a.bank+"/ingest", body) }
	first := ingest(`{"items":[{"text":"red notes","tags":["t1"]}]}`)
	id := first["document_ids"].([]any)[0].(string)
	same(t, "operations of a waited ingest", pick(first, "operation_ids", "unchanged_document_ids"), []any{[]any{}, []any{}})
	doc := a.ok("GET", docs+id, "")
	same(t, "document", pick(doc, "filename", "content_type", "media_type", "status", "tags", "has_original", "document_url"),
		[]any{id + ".md", "text/markdown", "text", "ready", []any{"t1"}, true, base + docs + id + "/file"})
	same(t, "passages", doc["passages"].([]any)[0].(map[string]any)["text"], "red notes")

	body := `{"items":[{"document_id":"a/b c","text":"blue","filename":"my notes é.md","tags":["x","y"]}]}`
	ingest(body)
	same(t, "same again", ingest(strings.Replace(body, `"x","y"`, `"y","x"`, 1))["unchanged_document_ids"], []any{"a/b c"})
	file := a.send(httptest.NewRequest("GET", base+docs+"a%2Fb%20c/file", nil))
	same(t, "file", []any{file.Code, file.Body.String(), file.Header().Get("Content-Type"), file.Header().Get("Content-Disposition")},
		[]any{200, "blue", "text/markdown; charset=utf-8", `inline; filename="my_notes__.md"; filename*=UTF-8''my%20notes%20%C3%A9.md`})
	stored := len(a.Files())
	same(t, "changed", ingest(strings.Replace(body, "blue", "green", 1))["unchanged_document_ids"], []any{})
	same(t, "old file dropped", len(a.Files()), stored)

	a.refused("POST", "/"+a.bank+"/ingest", `{"items":[{"document_id":"d","text":"1"},{"document_id":"d","text":"2"}]}`, 400, "d")
	a.refused("POST", "/"+a.bank+"/ingest", `{"items":[{"text":"1","strategy":"slides"}]}`, 400, "slides")
	a.refused("POST", "/"+a.bank+"/ingest", `{"items":[{"document_id":"bad","text":"bad"}]}`, 400, "this file cannot be read")

	a.Refuse = func([]string) error { return unreachable{errors.New("connection refused")} }
	if st, answer := a.do("POST", "/"+a.bank+"/ingest", `{"items":[{"document_id":"e","text":"red"}]}`); st != 503 {
		t.Errorf("embedder down: %d %v", st, answer)
	}
	same(t, "delete", a.ok("DELETE", docs+"a/b%20c", ""), map[string]any{"deleted": true})
	a.refused("DELETE", docs+"a/b%20c", "", 404, "not found")
	a.refused("GET", docs+"nope/file", "", 404, "not found")
}

func TestFileIngest(t *testing.T) {
	a := newDBAPI(t, "HINDSIGHT_API_KB_MAX_FILE_MB=1")
	st, answer := a.upload(a.bank, `{"files":[{"document_id":"photo","tags":["b"]},{"document_id":"notes"}]}`,
		upload{"photo.png", "application/octet-stream", "file:pixels"}, upload{"notes.md", "text/markdown; charset=utf-8", "red"})
	if st != 202 {
		t.Fatalf("%d %v", st, answer)
	}
	same(t, "ids", answer["document_ids"], []any{"photo", "notes"})
	operation := answer["operation_ids"].([]any)
	if len(operation) != 2 || operation[0] != operation[1] {
		t.Fatalf("operations %v", operation)
	}
	if err := a.run(); err != nil {
		t.Fatal(err)
	}
	doc := a.ok("GET", "/"+a.bank+"/documents/photo", "")
	same(t, "typed by its name", pick(doc, "content_type", "media_type", "status", "tags"), []any{"image/png", "image", "ready", []any{"b"}})
	url := doc["passages"].([]any)[0].(map[string]any)["passage_url"].(string)
	same(t, "passage url", url, base+"/"+a.bank+"/documents/photo/passages/0/media")
	media := a.send(httptest.NewRequest("GET", url, nil))
	same(t, "media", []any{media.Code, media.Body.String(), media.Header().Get("Content-Type"), media.Header().Get("Cache-Control")},
		[]any{200, "pixels", "image/png", "private, max-age=3600"})
	for _, p := range []string{"notes/passages/0/media", "photo/passages/9/media", "nope/passages/0/media"} {
		a.refused("GET", "/"+a.bank+"/documents/"+p, "", 404, "this passage has no media")
	}

	if st, answer := a.upload(a.bank, "", upload{"empty.md", "text/markdown", ""}); st != 400 || !strings.Contains(answer["detail"].(string), "is empty") {
		t.Errorf("empty: %d %v", st, answer)
	}
	big := upload{"big.md", "text/markdown", strings.Repeat("x", 1<<20+1)}
	if st, answer := a.upload(a.bank, "", big); st != 413 || !strings.Contains(answer["detail"].(string), "the limit is 1MB") {
		t.Errorf("big: %d %v", st, answer)
	}
	big.data = big.data[1:]
	if st, answer := a.upload(a.bank, "", big); st != 202 {
		t.Errorf("at the limit: %d %v", st, answer)
	}
}

type unreachable struct{ error }

func (unreachable) PyClass() string { return "ClientConnectorError" }

// run executes the bank's pending children as the worker would, and answers the last failure.
func (a *dbAPI) run() (failure error) {
	a.t.Helper()
	for _, raw := range a.column("SELECT task_payload::text FROM "+table("async_operations")+
		" WHERE bank_id = $1 AND task_payload IS NOT NULL AND status = 'pending' ORDER BY created_at", a.bank) {
		v, err := pyjson.LoadsString(raw)
		if err != nil {
			a.t.Fatal(err)
		}
		ctx := fq.WithSchema(context.Background(), schema)
		if err := a.RunTask(ctx, v.(*pyjson.OrderedMap), 0); err != nil {
			failure = err
		}
	}
	a.exec("UPDATE "+table("async_operations")+" SET status = 'completed' WHERE bank_id = $1", a.bank)
	return failure
}

func TestOperationRoutes(t *testing.T) {
	a := newDBAPI(t, "HINDSIGHT_API_KB_INGEST_CHILD_BYTES=3")
	ops := "/" + a.bank + "/operations"
	answer := a.ok("POST", "/"+a.bank+"/ingest", `{"async":true,"items":[{"document_id":"a","text":"red"},{"document_id":"b","text":"blue"}]}`)
	parent := answer["operation_ids"].([]any)[0].(string)
	same(t, "documents", answer["document_ids"], []any{"a", "b"})
	same(t, "pending", a.ok("GET", "/"+a.bank+"/documents/a", "")["status"], "pending")

	all := a.ok("GET", ops, "")
	same(t, "all operations", pick(all, "bank_id", "total", "limit", "offset"), []any{a.bank, 3.0, 20.0, 0.0})
	children := a.ok("GET", ops+"?exclude_parents=true&type=knowledge_ingest&limit=1", "")
	same(t, "children", []any{children["total"], len(children["operations"].([]any))}, []any{2.0, 1})
	got := a.ok("GET", ops+"/"+parent, "")
	same(t, "parent", pick(got, "operation_id", "operation_type", "status"), []any{parent, "knowledge_ingest", "pending"})
	if n := len(got["child_operations"].([]any)); n != 2 {
		t.Errorf("%d children", n)
	}

	child := children["operations"].([]any)[0].(map[string]any)["id"].(string)
	payload := a.ok("GET", ops+"/"+child+"?include_payload=true", "")["task_payload"].(map[string]any)
	same(t, "payload", pick(payload, "type", "operation_id", "bank_id"), []any{"knowledge_ingest", child, a.bank})

	a.refused("POST", ops+"/"+child+"/retry", "", 409, "")
	same(t, "cancel", pick(a.ok("DELETE", ops+"/"+child, ""), "success", "operation_id"), []any{true, child})
	same(t, "retry", pick(a.ok("POST", ops+"/"+child+"/retry", ""), "success", "operation_id"), []any{true, child})
	a.ok("DELETE", ops+"/"+child, "")
	same(t, "delete", pick(a.ok("DELETE", ops+"/"+child+"/delete", ""), "success"), []any{true})
	missing := ids.NewUUID().String()
	a.refused("DELETE", ops+"/"+missing, "", 404, "not found")
	a.refused("POST", ops+"/"+missing+"/retry", "", 404, "not found")
	a.refused("DELETE", ops+"/"+missing+"/delete", "", 404, "not found")
}

func TestSearchRoute(t *testing.T) {
	a := newDBAPI(t)
	a.ok("POST", "/"+a.bank+"/ingest", `{"items":[{"document_id":"notes","text":"red notes","filename":"notes.md","tags":["a"]}]}`)
	a.Found()
	path := "/" + a.bank + "/search"
	picture := base64.StdEncoding.EncodeToString([]byte("pixels"))
	got := a.ok("POST", path, `{"query":"red","query_image":"`+picture+`","tags":["a"],"tags_match":"all_strict","media_types":[],
		"document_ids":["notes"],"tag_groups":[{"tags":["a"],"match":"any"}],"trace":true,"budget":"low"}`)
	same(t, "hit", got["results"], []any{map[string]any{
		"index": 0.0, "media_type": "text", "text": "red notes", "page": nil, "start_ms": nil, "end_ms": nil, "passage_url": nil,
		"view_of": nil, "document_id": "notes", "filename": "notes.md", "tags": []any{"a"},
		"document_url": base + "/" + a.bank + "/documents/notes/file",
	}})
	trace := got["trace"].(map[string]any)
	hit := trace["hits"].([]any)[0].(map[string]any)
	same(t, "trace", pick(trace, "budget", "depth", "max_tokens"), []any{"low", 1.0, 4096.0})
	same(t, "trace hit", pick(hit, "rank", "outcome", "result_rank", "document_id", "snippet", "score", "similarity"),
		[]any{1.0, "returned", 1.0, "notes", "red notes", 0.5, 0.5})
	filters := a.Searches()[0].Filters
	same(t, "filters", []any{filters.Tags, string(filters.TagsMatch), filters.DocumentIDs, filters.MediaTypes == nil, len(filters.TagGroups)},
		[]any{[]string{"a"}, "all_strict", []string{"notes"}, true, 1})

	same(t, "no trace", a.ok("POST", path, `{"query":"red"}`)["trace"], nil)
	a.refused("POST", path, `{}`, 400, "query")
	a.refused("POST", path, `{"query":"red","tag_groups":[{"tags":["a"],"match":"nope"}]}`, 422, "tag_groups")
}

func TestWhatNoAnswerNamesIsAPlain500(t *testing.T) {
	a := newDBAPI(t)
	for _, path := range []string{"documents", "tags", "operations"} {
		w := a.send(httptest.NewRequest("GET", base+"/"+a.bank+"/"+path+"?offset=99999999999999999999999", nil))
		if w.Code != 500 || w.Body.String() != "Internal Server Error" {
			t.Errorf("%s: %d %q", path, w.Code, w.Body)
		}
	}
	a.Refuse = func([]string) error { return errors.New("boom") }
	req := httptest.NewRequest("POST", base+"/"+a.bank+"/ingest", strings.NewReader(`{"items":[{"text":"red"}]}`))
	req.Header.Set("Content-Type", "application/json")
	if w := a.send(req); w.Code != 500 || w.Body.String() != "Internal Server Error" {
		t.Errorf("%d %q", w.Code, w.Body)
	}
}

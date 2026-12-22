//go:build integration

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	neturl "net/url"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// sendArchive posts data as the uploaded file.
func (r *webhookRig) sendArchive(path string, data []byte) (int, map[string]any) {
	r.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	f, _ := w.CreateFormFile("file", "a.zip")
	_, _ = f.Write(data)
	_ = w.Close()
	resp, err := http.Post(r.base+path, w.FormDataContentType(), &b)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (r *webhookRig) get(path string) (*http.Response, []byte) {
	r.t.Helper()
	resp, err := http.Get(r.base + path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return resp, data
}

func (r *webhookRig) text(sql string, args ...any) string {
	r.t.Helper()
	c, err := r.pool.Acquire(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	var s string
	if err := c.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

func TestTransferRoutes(t *testing.T) {
	r, s := newLexServer(t)
	ops, files := fq.TableExplicit("async_operations", webhookTenant), fq.TableExplicit("file_storage", webhookTenant)
	src := newBankID("tr ü")
	path := "/v1/default/banks/" + strings.ReplaceAll(src, " ", "%20")
	r.exec("INSERT INTO "+fq.TableExplicit("banks", webhookTenant)+" (bank_id) VALUES ($1)", src)
	r.exec("INSERT INTO "+fq.StoreTableExplicit("documents", webhookTenant)+" (id, bank_id, original_text) VALUES ('d1', $1, 'text')", src)
	r.exec("INSERT INTO "+fq.StoreTableExplicit("memory_units", webhookTenant)+" (bank_id, document_id, text, fact_type, event_date) VALUES ($1, 'd1', 'Anna keeps the key', 'world', now())", src)

	// finish runs the submitted operation as the worker does and returns its id and result_metadata.
	finish := func(st int, body map[string]any) (string, map[string]any) {
		t.Helper()
		if st != http.StatusAccepted || body["status"] != "pending" {
			t.Fatalf("submit: %d %v", st, body)
		}
		id := body["operation_id"].(string)
		task, err := pyjson.LoadsString(r.text("SELECT task_payload::text FROM "+ops+" WHERE operation_id = $1", id))
		if err != nil {
			t.Fatal(err)
		}
		p := task.(*pyjson.OrderedMap)
		typ, _ := p.Get("type")
		run := map[any]func(context.Context, *pyjson.OrderedMap, string) error{"export_documents": s.Transfer().RunExportDocuments, "export_bank": s.Transfer().RunExportBank,
			"import_documents": s.Transfer().RunImportDocuments, "import_bank": s.Transfer().RunImportBank, "clone_bank": s.Transfer().RunCloneBank}[typ]
		if err := run(fq.WithSchema(context.Background(), webhookTenant), p, id); err != nil {
			t.Fatal(err)
		}
		r.exec("UPDATE "+ops+" SET status = 'completed' WHERE operation_id = $1", id)
		var md map[string]any
		if err := json.Unmarshal([]byte(r.text("SELECT result_metadata::text FROM "+ops+" WHERE operation_id = $1", id)), &md); err != nil {
			t.Fatal(err)
		}
		return id, md
	}

	id, md := finish(r.do("POST", path+"/transfer/export", nil))
	url := md["download_url"].(string)
	resp, archive := r.get(url)
	name := strings.TrimPrefix(src, "tr ü")
	want := `attachment; filename="tr__` + name + `-documents.zip"; filename*=UTF-8''tr%20%C3%BC` + name + `-documents.zip`
	if resp.StatusCode != 200 || float64(len(archive)) != md["byte_size"] || resp.ContentLength != int64(len(archive)) ||
		resp.Header.Get("Content-Type") != "application/zip" || resp.Header.Get("Content-Disposition") != want {
		t.Fatalf("download: %d, %d bytes, %v", resp.StatusCode, len(archive), resp.Header)
	}
	other := newBankID("tr")
	for _, p := range []string{strings.Replace(url, "transfer.zip", "none.zip", 1), "/v1/default/files/download/banks/x/y", "/v1/default/files/download/a",
		"/v1/default/files/download/tenants/public/banks/" + strings.TrimPrefix(url, "/v1/default/files/download/tenants/"+webhookTenant+"/banks/"),
		"/v1/default/files/download/banks/" + other + "/%2e%2e/z"} {
		if resp, body := r.get(p); resp.StatusCode != 404 || string(body) != `{"detail":"File not found"}` {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}

	st, body := r.sendArchive(path+"/transfer/import?target_bank_id="+other, archive)
	if _, md := finish(st, body); md["facts_imported"] != 1.0 || md["target_bank_id"] != other {
		t.Errorf("restore: %v", md)
	}
	if n := r.count("SELECT count(*) FROM " + files + " WHERE storage_key LIKE '%/imports/%'"); n != 0 {
		t.Errorf("%d uploaded archives were left behind", n)
	}
	if st, body := r.do("DELETE", path+"/operations/"+id+"/delete", nil); st != 200 {
		t.Errorf("delete the export: %d %v", st, body)
	}
	if resp, _ := r.get(url); resp.StatusCode != 404 {
		t.Errorf("the archive outlived its operation: %d", resp.StatusCode)
	}

	_, md = finish(r.do("POST", path+"/transfer/export?include_bank_config=false&document_id=d1", nil))
	_, documents := r.get(md["download_url"].(string))
	st, body = r.sendArchive(path+"/transfer/import?mode=merge&document_conflict=new-id", documents)
	if _, md := finish(st, body); md["documents_imported"] != 1.0 || len(md["remapped_document_ids"].(map[string]any)) != 1 {
		t.Errorf("merge: %v", md)
	}
	st, body = r.sendArchive(path+"/document-transfer", documents)
	if _, md := finish(st, body); md["documents_skipped"] != 1.0 {
		t.Errorf("import: %v", md)
	}
	clone := newBankID("tr")
	if _, md := finish(r.do("POST", path+"/clone?target_bank_id="+clone, nil)); md["documents_imported"] != 2.0 {
		t.Errorf("clone: %v", md)
	}

	for _, c := range []struct {
		path    string
		archive bool
		status  int
		detail  string
	}{
		{"/v1/default/banks/none/document-transfer/export", false, 404, "Bank 'none' not found"},
		{"/v1/default/banks/none/transfer/export", false, 404, "Bank 'none' not found"},
		{"/v1/default/banks/none/clone?target_bank_id=x", false, 404, "Bank 'none' not found"},
		{path + "/transfer/export?include_data=false&include_bank_config=false", false, 400, "Nothing to export: set at least one of include_data, include_bank_config, include_history"},
		{path + "/transfer/export?document_id=d1", false, 400, "include_bank_config and include_history are only supported for a whole-bank export (omit document_id)"},
		{path + "/document-transfer/export?document_id=d1&include_observations=true", false, 400, "include_observations and include_knowledge_base are only supported when exporting the whole bank (omit document_id)"},
		{path + "/document-transfer?on_conflict=x", true, 400, "Invalid on_conflict 'x' (expected skip|replace|new-id)"},
		{path + "/transfer/import?mode=x", true, 400, "Invalid mode 'x' (expected restore|merge)"},
		{path + "/transfer/import?document_conflict=x", true, 400, "Invalid document_conflict 'x' (expected skip|replace|new-id)"},
		{path + "/transfer/import?mode=merge&target_bank_id=x", true, 400, "target_bank_id is only valid in restore mode; merge imports into {bank_id}"},
		{path + "/transfer/import?mode=merge&include_history=false", true, 400, "include_data / include_bank_config / include_history apply to mode=restore; a merge imports the archive's documents only"},
		{path + "/transfer/import?target_bank_id=" + other, true, 400, "Target bank '" + other + "' already exists; a bank restore writes into a fresh bank (it is not a merge). Delete it first, or choose a different target bank id."},
		{path + "/clone?target_bank_id=" + other, false, 400, "Target bank '" + other + "' already exists; a clone writes into a fresh bank (it is not a merge). Delete it first, or choose a different target bank id."},
		{path + "/clone?target_bank_id=" + neturl.QueryEscape(src), false, 400, "A bank cannot be cloned onto itself; choose a different target_bank_id"},
		{path + "/clone?target_bank_id=x&include_data=false&include_bank_config=false", false, 400, "Nothing to clone: set at least one of include_data, include_bank_config, include_history"},
	} {
		st, body := 0, map[string]any(nil)
		if c.archive {
			st, body = r.sendArchive(c.path, archive)
		} else {
			st, body = r.do("POST", c.path, nil)
		}
		if st != c.status || body["detail"] != c.detail {
			t.Errorf("%s: %d %v", c.path, st, body)
		}
	}
}

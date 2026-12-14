package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

// Operation types that only the Python worker runs, and those of them a plain request to Python
// queues (the imports need an archive, the index maintenance a threshold).
var (
	unported       = []string{"file_convert_retain", "import_documents", "export_documents", "export_bank", "import_bank", "clone_bank", "vector_index_maintenance", "knowledge_ingest"}
	unportedQueued = []string{"clone_bank", "export_bank", "export_documents", "file_convert_retain", "knowledge_ingest"}
)

func upload(field, filename, request string) (body []byte, contentType string) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	p, _ := w.CreateFormFile(field, filename)
	_, _ = io.WriteString(p, "Anna Keller keeps the spare key in the blue box.")
	if request != "" {
		_ = w.WriteField("request", request)
	}
	_ = w.Close()
	return b.Bytes(), w.FormDataContentType()
}

// unportedRequests sends, through hsfront and with no worker running, every request that makes Python
// queue a task Go does not run, the knowledge-bank tools of its MCP endpoint included. The hybrid must
// queue none of them; the control, Python behind the same front, shows that the requests are valid.
func (f *fleet8) unportedRequests(ctx context.Context, b string) error {
	if err := f.seq(ctx, f.write(sPy, syncRetain(b, "n-a", h8Facts[0])), f.drain()); err != nil {
		return err
	}
	port, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	front, err := proc.StartServer(ctx, proc.ServerSpec{Name: "hsfront", Path: f.t.frontBin,
		Args: []string{"-listen", "127.0.0.1:" + itoa(port), "-go", f.goAPI.url(), "-python", f.pyAPI.url(), "-log", filepath.Join(f.dir, "hsfront.jsonl")},
		Env:  baseEnv(), WorkDir: filepath.Join(f.dir, "hsfront-cwd"), Port: port, LogPath: filepath.Join(f.dir, "logs", "hsfront.log"), Ready: 30 * time.Second})
	if err != nil {
		return err
	}
	defer func() { _ = front.Stop() }()

	kb := b + "-kb"
	bank, kbank := "/v1/default/banks/"+b, "/v1/default/knowledge-banks"
	files, filesType := upload("files", "note.txt", "{}")
	archive, archiveType := upload("file", "bank.zip", "")
	const js = "application/json"
	var answers []string
	for _, q := range []struct {
		path, contentType string
		body              []byte
	}{
		{bank + "/files/retain", filesType, files},
		{bank + "/document-transfer/export", js, nil},
		{bank + "/document-transfer", archiveType, archive},
		{bank + "/transfer/export", js, nil},
		{bank + "/transfer/import", archiveType, archive},
		{bank + "/clone?target_bank_id=" + b + "-clone", js, nil},
		{kbank, js, []byte(`{"bank_id": "` + kb + `"}`)},
		{kbank + "/" + kb + "/ingest", js, []byte(`{"items": [{"document_id": "d", "text": "Anna keeps the spare key."}], "async": true}`)},
		{kbank + "/" + kb + "/files/ingest", filesType, files},
	} {
		st, _, body, err := post(ctx, front.BaseURL+q.path, q.contentType, "", q.body)
		if err != nil {
			return err
		}
		answers = append(answers, fmt.Sprintf("POST %s %d %s", q.path, st, trunc(string(body), 160)))
	}
	tools, err := mcpCalls(ctx, front.BaseURL+"/mcp/",
		`{"name": "create_knowledge_bank", "arguments": {"bank_id": "`+kb+`"}}`,
		`{"name": "ingest_knowledge_text", "arguments": {"bank_id": "`+kb+`", "document_id": "m", "text": "Anna keeps the spare key in the blue box."}}`)
	answers = append(answers, tools...)
	if err := errors.Join(err, writeJSON(filepath.Join(f.dir, "unported-requests.json"), answers)); err != nil {
		return err
	}

	var queued []string
	if err := f.db.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT operation_type ORDER BY operation_type), '{}') FROM public.async_operations
		WHERE operation_type = ANY($1) OR task_payload ? '_file_metadata'`, unported).Scan(&queued); err != nil {
		return err
	}
	f.notes["queued_for_python_only"] = strings.Join(queued, ",")
	if !f.mixed && !slices.Equal(queued, unportedQueued) {
		return fmt.Errorf("python queued %v, want %v", queued, unportedQueued)
	}
	if _, err := f.db.Exec(ctx, `DELETE FROM public.async_operations WHERE operation_type = ANY($1)`, unported); err != nil {
		return err
	}
	return f.call8(ctx, f.pyAPI, "DELETE", kbank+"/"+kb, nil)
}

func post(ctx context.Context, url, contentType, session string, body []byte) (int, string, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Mcp-Session-Id"), b, err
}

// mcpCalls opens an MCP session and runs the tool calls, each of which must succeed.
func mcpCalls(ctx context.Context, url string, calls ...string) ([]string, error) {
	const js = "application/json"
	st, session, body, err := post(ctx, url, js, "", []byte(`{"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "hsstress", "version": "1"}}}`))
	if err != nil || st != http.StatusOK {
		return nil, fmt.Errorf("mcp initialize: %d %s %v", st, trunc(string(body), 300), err)
	}
	if st, _, body, err = post(ctx, url, js, session, []byte(`{"jsonrpc": "2.0", "method": "notifications/initialized"}`)); err != nil || st/100 != 2 {
		return nil, fmt.Errorf("mcp initialized: %d %s %v", st, trunc(string(body), 300), err)
	}
	var out []string
	for i, c := range calls {
		st, _, body, err := post(ctx, url, js, session, fmt.Appendf(nil, `{"jsonrpc": "2.0", "id": %d, "method": "tools/call", "params": %s}`, i+1, c))
		out = append(out, fmt.Sprintf("mcp %s %d %s", c, st, trunc(string(body), 600)))
		if err != nil || st != http.StatusOK {
			return out, fmt.Errorf("mcp %s: %d %v", c, st, err)
		}
		data := body
		for _, line := range strings.Split(string(body), "\n") {
			if d, ok := strings.CutPrefix(strings.TrimSpace(line), "data: "); ok {
				data = []byte(d)
			}
		}
		var reply struct {
			Result *struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(data, &reply); err != nil || reply.Result == nil || reply.Result.IsError ||
			len(reply.Result.Content) == 0 || strings.Contains(reply.Result.Content[0].Text, `"error"`) {
			return out, fmt.Errorf("mcp %s failed: %s", c, trunc(string(data), 400))
		}
	}
	return out, nil
}

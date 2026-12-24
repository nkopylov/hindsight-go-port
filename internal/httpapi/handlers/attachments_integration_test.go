//go:build integration

package handlers

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
)

type attachmentRig struct {
	*webhookRig
	mu    sync.Mutex
	chats []string
}

func newAttachmentRig(t *testing.T, extraEnv ...string) *attachmentRig {
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := &attachmentRig{}
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		if strings.HasSuffix(req.URL.Path, "/chat/completions") {
			r.mu.Lock()
			r.chats = append(r.chats, string(body))
			r.mu.Unlock()
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		fake.Handler().ServeHTTP(w, req)
	}))
	t.Cleanup(llm.Close)
	r.webhookRig = newWebhookRig(t, webhookDB(t), append([]string{"HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_MODEL=gpt-test",
		"HINDSIGHT_API_LLM_BASE_URL=" + llm.URL + "/v1", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + llm.URL + "/v1",
		"HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false", "HINDSIGHT_API_RETAIN_ATTACHMENT_MAX_COUNT=2"}, extraEnv...)...)
	if err := r.emb.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.do("DELETE", "/v1/default/banks/att_it", nil)
	t.Cleanup(func() { r.do("DELETE", "/v1/default/banks/att_it", nil) })
	return r
}

func picture(data string) map[string]any {
	return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png",
		"data": base64.StdEncoding.EncodeToString([]byte(data))}}
}

func attachmentID(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])[:12]
}

func (r *attachmentRig) retain(want int, items ...map[string]any) map[string]any {
	r.t.Helper()
	code, out := r.do("POST", "/v1/default/banks/att_it/memories", map[string]any{"items": items})
	if code != want {
		r.t.Fatalf("retain answered %d: %v", code, out)
	}
	return out
}

// stored reports the attachment's status and how many copies of its bytes and rows are left.
func (r *attachmentRig) stored(data string) (status, files, rows int) {
	r.t.Helper()
	c, err := r.pool.Acquire(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	id := attachmentID(data)
	if err := c.QueryRow(r.t.Context(), `SELECT (SELECT count(*) FROM `+webhookTenant+`.file_storage WHERE storage_key LIKE '%/att_it/%sha256-' || $1 || '%'),
		(SELECT count(*) FROM `+webhookTenant+`.attachments WHERE bank_id = 'att_it' AND short_id = $1)`, id).Scan(&files, &rows); err != nil {
		r.t.Fatal(err)
	}
	status, _ = r.do("GET", "/v1/default/banks/att_it/attachments/"+id, nil)
	return status, files, rows
}

func (r *attachmentRig) wantStored(data string, status, copies int) {
	r.t.Helper()
	if s, files, rows := r.stored(data); s != status || files != copies || rows != copies {
		r.t.Errorf("%s: status %d, %d files, %d rows; want %d and %d copies", data, s, files, rows, status, copies)
	}
}

func TestAttachmentLifecycle(t *testing.T) {
	r := newAttachmentRig(t)
	words := map[string]any{"type": "text", "text": "Anna climbed the tall mountain in July."}
	r.retain(200, map[string]any{"document_id": "a", "content": []any{words, picture("shared"), picture("own")}},
		map[string]any{"document_id": "b", "content": []any{picture("shared"), words}})
	sent := 0
	for _, c := range r.chats {
		sent += strings.Count(c, `"image_url":{`)
	}
	if sent != 3 {
		t.Errorf("%d images reached the model, want 3", sent)
	}
	r.wantStored("shared", 200, 2)
	r.wantStored("own", 200, 1)

	resp, err := http.Get(r.base + "/v1/default/banks/att_it/attachments/" + attachmentID("own"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	h := resp.Header
	if string(body) != "own" || h.Get("Content-Type") != "image/png" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Cache-Control") != "private, max-age=31536000, immutable" {
		t.Errorf("got %q with %v", body, h)
	}

	r.retain(200, map[string]any{"document_id": "a", "content": []any{words, picture("shared")}})
	r.wantStored("own", 404, 0)
	r.retain(200, map[string]any{"document_id": "a", "update_mode": "append", "content": []any{picture("added")}})
	r.wantStored("added", 200, 1)
	r.wantStored("shared", 200, 2)

	r.do("DELETE", "/v1/default/banks/att_it/documents/a", nil)
	r.wantStored("added", 404, 0)
	r.wantStored("shared", 200, 1)
	r.do("DELETE", "/v1/default/banks/att_it/memories", nil)
	r.wantStored("shared", 404, 0)
}

func TestAttachmentsRefused(t *testing.T) {
	r := newAttachmentRig(t)
	broken := picture("x")
	broken["source"].(map[string]any)["data"] = "abc"
	for _, c := range []struct {
		blocks []any
		want   string
	}{
		{[]any{broken}, "items[1].content[0]: attachment source data is not valid base64: Incorrect padding"},
		{[]any{picture("1"), picture("2"), picture("3")}, "items[1] carries more than 2 attachments. Split the content across several items."},
	} {
		out := r.retain(400, map[string]any{"document_id": "ok", "content": []any{picture("fine")}},
			map[string]any{"content": c.blocks})
		if d, _ := out["detail"].(string); d != c.want {
			t.Errorf("got %q, want %q", d, c.want)
		}
	}
	r.wantStored("fine", 404, 0)
	if len(r.chats) != 0 {
		t.Errorf("%d model calls for refused retains", len(r.chats))
	}
}

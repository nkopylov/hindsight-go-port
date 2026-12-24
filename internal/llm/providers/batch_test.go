package providers_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	datasetID = regexp.MustCompile(`hs-batch-(in|out)-[0-9a-f]{32}`)
	batchSkip = []string{"Accept-Encoding", "Content-Length", "Content-Type", "User-Agent"}
)

// The recordings are what Hindsight's providers send and make of the answers (tools/batchcompare/record.py).
func TestBatchRecordings(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "..", "..", "testdata", "llm", "batch", "*.json"))
	if len(files) < 30 {
		t.Fatalf("%d recordings", len(files))
	}
	for _, f := range files {
		t.Run(strings.TrimSuffix(filepath.Base(f), ".json"), func(t *testing.T) { replayBatch(t, readJSON(t, f)) })
	}
}

func replayBatch(t *testing.T, c any) {
	var url string
	seen := []any{}
	hide := func(s string) string {
		return strings.ReplaceAll(datasetID.ReplaceAllString(s, "hs-batch-$1-<id>"), url, "{url}")
	}
	replies := get(c, "replies").([]any)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/files/errors/content" { // Hindsight does not read it
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body, kind := string(raw), r.Header.Get("Content-Type")
		if form, boundary, ok := strings.Cut(kind, "; boundary="); ok {
			body, kind = strings.ReplaceAll(body, boundary, "BOUNDARY"), form
		}
		headers := object()
		var names []string
		for k := range r.Header {
			if !slices.Contains(batchSkip, k) && r.Header.Get(k) != "*/*" {
				names = append(names, k)
			}
		}
		slices.Sort(names)
		for _, k := range names {
			headers.Set(strings.ToLower(k), r.Header.Get(k))
		}
		seen = append(seen, object("method", r.Method, "path", hide(r.RequestURI), "type", kind, "headers", headers, "body", hide(body)))
		if len(seen) > len(replies) {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		reply := replies[len(seen)-1]
		m, _ := reply.(*pyjson.OrderedMap)
		out, scripted := reply, m != nil && get(m, "body") != nil && get(m, "name") == nil
		if scripted {
			out = get(m, "body")
		}
		w.Header().Set("Content-Type", "application/json")
		if h, ok := get(reply, "headers").(*pyjson.OrderedMap); ok && scripted {
			for k, v := range h.All() {
				w.Header().Set(k, strings.ReplaceAll(v.(string), "{url}", url))
			}
		}
		if n, ok := get(reply, "status").(int64); ok && scripted {
			w.WriteHeader(int(n))
		}
		text, ok := out.(string)
		if !ok {
			text = dumps(t, out)
		}
		_, _ = io.WriteString(w, strings.ReplaceAll(text, "{url}", url))
	}))
	defer srv.Close()
	url = srv.URL

	env := []string{"HINDSIGHT_API_LLM_API_KEY=secret"}
	for k, v := range get(c, "env").(*pyjson.OrderedMap).All() {
		env = append(env, k+"="+strings.ReplaceAll(v.(string), "{url}", url))
		if !strings.HasPrefix(k, "HINDSIGHT") {
			t.Setenv(k, strings.ReplaceAll(v.(string), "{url}", url))
		}
	}
	cfg, err := config.Parse(env)
	if err != nil {
		t.Fatal(err)
	}
	p, err := providers.LLM(cfg, providers.Default, clock.Real{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := p.BatchMember("").Impl.(llm.Batcher)
	var requests []llm.BatchRequest
	for _, r := range get(c, "requests").([]any) {
		requests = append(requests, llm.BatchRequest{CustomID: r.([]any)[0].(string), Body: r.([]any)[1].(*pyjson.OrderedMap)})
	}

	got, ctx := object("account", hide(b.BatchAccount())), context.Background()
	raised := func(err error) any { return object("class", llm.PyClassOf(err), "error", hide(err.Error())) }
	id, err := b.SubmitBatch(ctx, requests)
	if err != nil {
		got.Set("submit", raised(err))
	} else {
		got.Set("submit", hide(id))
		if s, err := b.BatchStatus(ctx, id); err != nil {
			got.Set("status", raised(err))
		} else {
			got.Set("status", object("status", s.Status, "total", s.Total, "completed", s.Completed, "error", hide(s.Error)))
		}
		if rs, err := b.BatchResults(ctx, id); err != nil {
			got.Set("results", raised(err))
		} else {
			lines := []any{}
			for _, r := range rs {
				var content, failure any
				if r.Content != nil {
					content = *r.Content
				}
				if r.Error != "" {
					failure = r.Error
				}
				u := r.Usage
				lines = append(lines, object("custom_id", r.CustomID, "content", content, "usage", object("input_tokens", u.InputTokens, "output_tokens", u.OutputTokens,
					"total_tokens", u.TotalTokens, "cached_tokens", u.CachedTokens, "thoughts_tokens", u.ThoughtsTokens), "error", failure))
			}
			got.Set("results", lines)
		}
	}

	want := object()
	for k, v := range get(c, "out").(*pyjson.OrderedMap).All() {
		switch {
		case k == "submit" && get(v, "batch_id") != nil:
			v = get(v, "batch_id")
		case k == "status" && get(v, "status") != nil:
			text, _ := get(v, "error").(string)
			counts := get(v, "request_counts")
			v = object("status", get(v, "status"), "total", get(counts, "total"), "completed", get(counts, "completed"), "error", text)
		}
		want.Set(k, v)
	}
	if g, w := dumps(t, got), dumps(t, want); g != w {
		t.Errorf("outcome\n got %s\nwant %s", g, w)
	}
	wantSeen := get(c, "seen").([]any)
	for i := range max(len(seen), len(wantSeen)) {
		var g, w string
		if i < len(seen) {
			g = dumps(t, seen[i])
		}
		if i < len(wantSeen) {
			w = dumps(t, wantSeen[i])
		}
		if g != w {
			t.Errorf("request %d\n got %s\nwant %s", i, g, w)
		}
	}
}

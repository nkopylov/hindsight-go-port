//go:build oracle

package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type anyJSON struct{}

func (anyJSON) FormatName() string { return "_Format" }

// Both servers send Ollama the same native request, byte for byte, with the same headers.
func TestOracleOllamaRequest(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s := r.Method + " " + r.RequestURI + "\n"
		for _, k := range slices.Sorted(maps.Keys(r.Header)) {
			if !slices.Contains([]string{"Accept-Encoding", "Connection"}, k) {
				s += fmt.Sprintf("%s: %q\n", k, r.Header[k])
			}
		}
		seen = append(seen, s+string(body))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, `{"message": {"role": "assistant", "content": "{}"}, "done": true, "done_reason": "stop"}`)
	}))
	defer srv.Close()
	p, err := oracle.Start(oracle.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	t.Setenv("OPENAI_ORG_ID", "org")

	n := 8192
	for name, c := range map[string]struct {
		base, key, extra string
		numCtx           *int
		structured       bool
	}{
		"structured":       {base: srv.URL, structured: true},
		"num_ctx":          {base: srv.URL + "/v1", key: "secret", numCtx: &n},
		"trailing slash":   {base: srv.URL + "/v1/", numCtx: &n},
		"path without v1":  {base: srv.URL + "/ollama", numCtx: &n, structured: true},
		"extra body":       {base: srv.URL, extra: `{"think": "low", "options": {"top_p": 0.9, "num_ctx": 4096}, "keep_alive": -1}`, numCtx: &n},
		"extra body's own": {base: srv.URL, extra: `{"format": "json", "stream": false, "model": "é"}`, structured: true},
	} {
		t.Run(name, func(t *testing.T) {
			seen = nil
			const content = "Привет \"json\" <&> \u2028 🧠"
			args := map[string]any{"provider": "ollama", "api_key": c.key, "base_url": c.base, "response_format": c.structured,
				"content": content, "env": map[string]string{"OPENAI_ORG_ID": "org"}, "default_headers": map[string]string{"X-Configured": "1"}}
			o := openaicompat.Options{Provider: "ollama", APIKey: c.key, BaseURL: c.base, Model: "m", Timeout: 20, OllamaNumCtx: c.numCtx,
				DefaultHeaders: [][2]string{{"X-Configured", "1"}}}
			if c.numCtx != nil {
				args["ollama_num_ctx"] = *c.numCtx
			}
			if c.extra != "" {
				v, err := pyjson.LoadsString(c.extra)
				if err != nil {
					t.Fatal(err)
				}
				o.ExtraBody = v.(*pyjson.OrderedMap)
				args["extra_body"] = json.RawMessage(c.extra)
			}
			var failure *string
			if err := p.CallInto(context.Background(), "openaicompat.sdk_env", args, &failure); err != nil || failure != nil {
				t.Fatalf("Python: %v %v", err, failure)
			}
			l, err := openaicompat.New(o)
			if err != nil {
				t.Fatal(err)
			}
			params := llm.CallParams{Messages: []llm.Message{{Role: "user", Content: content}}, Scope: "memory", SkipValidation: true}
			if c.structured {
				params.ResponseFormat = anyJSON{}
			}
			if _, err := l.Call(context.Background(), params); err != nil {
				t.Fatal(err)
			}
			if len(seen) != 2 || seen[0] != seen[1] {
				t.Errorf("Python and Go sent\n%q", seen)
			}
		})
	}
}

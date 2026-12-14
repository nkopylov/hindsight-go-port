package llm_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/gemini"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// The reflect tool turns through the Gemini provider send the reference's requests (the turn's
// schema as responseJsonSchema) and give its result: calls, finish reason and the usage of every
// request of the turn.
func TestCallWithToolsGemini(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "llm", "gemini", "tools-*.json"))
	if err != nil || len(files) < 10 {
		t.Fatalf("%d goldens (%v); run tools/goldens/gemini.py", len(files), err)
	}
	for _, f := range files {
		t.Run(strings.TrimSuffix(filepath.Base(f), ".json"), func(t *testing.T) {
			load := func(path string) any {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				v, err := pyjson.Loads(raw)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			g := load(f)
			replies := field(t, g, "args", "replies").([]any)
			var bodies []any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				var body json.RawMessage = raw
				v, _ := pyjson.Loads(body)
				bodies = append(bodies, v)
				w.Header().Set("content-type", "application/json")
				_, _ = io.WriteString(w, dumps(t, field(t, replies[min(len(bodies), len(replies))-1], "body")))
			}))
			defer srv.Close()
			impl, err := gemini.New(gemini.Options{APIKey: "k", BaseURL: srv.URL, Model: "gemini-2.5-flash"})
			if err != nil {
				t.Fatal(err)
			}
			turn := load(filepath.Join(goldenDir, str(field(t, g, "args", "turn"))))
			params := paramsOf(t, field(t, turn, "input"), true)
			retries, pause := 1, 0.0
			params.MaxRetries, params.InitialBackoff, params.MaxBackoff = &retries, &pause, &pause
			p := &llm.Provider{Name: "gemini", Model: "gemini-2.5-flash", Impl: impl}
			res, err := p.CallWithTools(context.Background(), params)
			if err != nil {
				t.Fatal(err)
			}
			want := field(t, g, "want", "requests").([]any)
			if len(bodies) != len(want) {
				t.Fatalf("%d requests, Python sent %d", len(bodies), len(want))
			}
			for i := range want {
				if got, w := dumps(t, bodies[i]), dumps(t, field(t, want[i], "body")); got != w {
					t.Errorf("request %d differs\n go %.3000s\n py %.3000s", i, got, w)
				}
			}
			if got, w := dumps(t, resultValue(res)), dumps(t, field(t, g, "want", "result")); got != w {
				t.Errorf("result differs\n go %s\n py %s", got, w)
			}
		})
	}
}

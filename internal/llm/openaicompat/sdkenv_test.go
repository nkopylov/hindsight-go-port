package openaicompat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

func TestSDKVariables(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(`{"choices": [{"message": {"content": "ok"}, "finish_reason": "stop"}]}`))
	}))
	defer srv.Close()
	t.Setenv("OPENAI_BASE_URL", srv.URL+"/env/v1")
	t.Setenv("OPENAI_ORG_ID", "org-1")
	t.Setenv("OPENAI_PROJECT_ID", "proj-1")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-A: env\nno colon\n x-b : env ")
	for _, c := range []struct{ base, path string }{{"", "/env/v1/chat/completions"}, {srv.URL + "/v1", "/v1/chat/completions"}} {
		l, err := New(Options{Provider: "openai", APIKey: "k", Model: "m", BaseURL: c.base, Timeout: 20, DefaultHeaders: [][2]string{{"x-a", "configured"}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.Call(context.Background(), llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}}); err != nil {
			t.Fatal(err)
		}
		if got.URL.Path != c.path {
			t.Errorf("base %q: path %s, want %s", c.base, got.URL.Path, c.path)
		}
		for name, want := range map[string]string{"OpenAI-Organization": "org-1", "OpenAI-Project": "proj-1", "X-A": "configured", "X-B": "env"} {
			if v := got.Header.Get(name); v != want {
				t.Errorf("%s: %q, want %q", name, v, want)
			}
		}
	}
}

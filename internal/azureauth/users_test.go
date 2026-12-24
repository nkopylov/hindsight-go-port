package azureauth_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings/dimension"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/parsers"
	"github.com/nkopylov/hindsight-go-port/internal/rerank/cohere"
)

// TestWhoSignsIn sends a request of each kind that takes azure-entra as its key.
func TestWhoSignsIn(t *testing.T) {
	answers := map[string]string{
		"/msi":                     `{"access_token":"entra","expires_on":"4102444800","expires_in":"86400"}`,
		"/openai/chat/completions": `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`,
		"/openai/responses":        `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`,
		"/openai/embeddings":       `{"data":[{"embedding":[1,2,3],"index":0}],"model":"m"}`,
		"/rerank":                  `{"results":[{"index":0,"relevance_score":0.5}]}`,
	}
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answers[r.URL.Path])
	}))
	defer srv.Close()
	for _, name := range []string{"AZURE_TOKEN_CREDENTIALS", "AZURE_TENANT_ID", "AZURE_CLIENT_ID", "IDENTITY_SERVER_THUMBPRINT"} {
		t.Setenv(name, "")
	}
	t.Setenv("IDENTITY_ENDPOINT", srv.URL+"/msi")
	t.Setenv("IDENTITY_HEADER", "h")
	ctx, key, model, base := context.Background(), "azure-entra", "m", srv.URL+"/openai"

	for _, provider := range []string{"openai", "openai-responses"} {
		l, err := openaicompat.New(openaicompat.Options{Provider: provider, APIKey: key, BaseURL: base, Model: model, Timeout: 20})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.Call(ctx, llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}, Scope: "memory"}); err != nil {
			t.Error(err)
		}
	}
	environ := []string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=" + key,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + base, "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=" + model,
		"HINDSIGHT_API_FILE_PARSER=markitdown", "HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_ENABLED=true", "HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_MODEL=" + model,
		"HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_API_KEY=" + key, "HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_BASE_URL=" + base}
	s, err := config.Parse(environ)
	if err != nil {
		t.Fatal(err)
	}
	b, err := dimension.FromConfig(&s.Static, environ)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := b.Dimension(ctx); n != 3 || err != nil {
		t.Error(n, err)
	}
	if _, err := cohere.New(key, model, srv.URL+"/rerank", 0, false).Rerank(ctx, "q", []any{"d"}); err != nil {
		t.Error(err)
	}
	p, err := parsers.New(&s.Static)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Convert(ctx, []string{"markitdown"}, []byte("\xff\xd8\xff"), "a.jpg"); err != nil {
		t.Error(err)
	}

	want := []string{"/msi ", "/openai/chat/completions Bearer entra", "/openai/responses Bearer entra", "/openai/embeddings Bearer entra", "/rerank Bearer entra",
		"/openai/chat/completions Bearer entra"}
	if !slices.Equal(seen, want) {
		t.Errorf("%s\nwant\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

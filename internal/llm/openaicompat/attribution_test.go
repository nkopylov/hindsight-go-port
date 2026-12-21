package openaicompat

import (
	"slices"
	"testing"
)

var openRouterAttribution = [][2]string{
	{"HTTP-Referer", "https://github.com/vectorize-io/hindsight"},
	{"X-OpenRouter-Title", "Hindsight"},
}

func clientHeaders(t *testing.T, provider string, own [][2]string) [][2]string {
	t.Helper()
	l, err := New(Options{Provider: provider, APIKey: "test-key", BaseURL: "https://example.test/v1", Model: "m", DefaultHeaders: own})
	if err != nil {
		t.Fatal(err)
	}
	return l.headers
}

// test_openrouter_attribution.py: the openrouter provider sends Hindsight's app headers unless
// the operator set any of HTTP-Referer, X-Title or X-OpenRouter-Title; other providers never do.
func TestOpenRouterAttribution(t *testing.T) {
	headers := clientHeaders(t, "openrouter", nil)
	for _, h := range openRouterAttribution {
		if !slices.Contains(headers, h) {
			t.Errorf("openrouter: %v missing from %v", h, headers)
		}
	}
	for _, own := range [][2]string{{"x-title", "Mine"}, {"HTTP-Referer", "https://mine.test"}, {"X-OpenRouter-Title", "Mine"}} {
		for _, h := range clientHeaders(t, "openrouter", [][2]string{own}) {
			if h[1] == "Hindsight" || h[1] == openRouterAttribution[0][1] {
				t.Errorf("own %v: default %v still sent", own, h)
			}
		}
	}
	for _, h := range clientHeaders(t, "openai", nil) {
		if slices.ContainsFunc(openRouterAttribution, func(a [2]string) bool { return a[0] == h[0] }) {
			t.Errorf("openai sends %v", h)
		}
	}
}

package replay

import (
	"context"
	"encoding/json"
	"testing"
)

type generateUpstream struct{ paths []string }

func (u *generateUpstream) Do(_ context.Context, path string, _ []byte) (*UpstreamResponse, error) {
	u.paths = append(u.paths, path)
	body := `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"thoughtsTokenCount":4,"totalTokenCount":9}}`
	return &UpstreamResponse{Status: 200, Headers: map[string]string{"content-type": "application/json"}, Body: []byte(body)}, nil
}

// A Gemini request is recorded and replayed as a chat request whose key names the model of its
// URL, and its startup probe goes to the _startup fixture.
func TestGenerateRecordReplay(t *testing.T) {
	const path = "/models/gemini-2.5-flash:generateContent"
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	probe := []byte(`{"contents":[{"parts":[{"text":"Say 'ok'"}],"role":"user"}],"generationConfig":{"maxOutputTokens":100}}`)
	body, _ := json.Marshal(map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "about " + u1}}}}})
	up := &generateUpstream{}
	var recorded string
	for _, mode := range []Mode{ModeRecord, ModeReplay} {
		h := newHarness(t, store, mode, up)
		h.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
		h.ctl("/_ctl/server-start", map[string]string{})
		if status, out := h.post("/v1"+path, probe); status != 200 {
			t.Fatalf("%s probe: %d %s", mode, status, out)
		}
		h.ctl("/_ctl/step", map[string]string{"name": "retain"})
		status, out := h.post("/v1"+path, body)
		if mode == ModeRecord {
			recorded = out
		}
		if status != 200 || out != recorded {
			t.Fatalf("%s: %d %s", mode, status, out)
		}
		log := h.p.Log()
		if len(log) != 2 || log[0].Step != StepStartup || log[1].Step != "retain" || log[1].Endpoint != "chat" || log[1].Usage == nil ||
			log[1].Usage.PromptTokens != 3 || log[1].Usage.CompletionTokens != 6 || log[1].Usage.ReasoningTokens != 4 {
			t.Fatalf("%s: log %+v", mode, log)
		}
	}
	if len(up.paths) != 2 || up.paths[0] != path || up.paths[1] != path {
		t.Fatalf("upstream paths %v", up.paths)
	}
	a, err := CanonicalGenerate("a:generateContent", body)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := CanonicalGenerate("b:generateContent", body); err != nil || a.Key == b.Key {
		t.Fatalf("two models share a key (%v)", err)
	}
}

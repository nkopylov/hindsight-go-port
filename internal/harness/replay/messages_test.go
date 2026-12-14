package replay

import (
	"context"
	"encoding/json"
	"testing"
)

type messagesUpstream struct{ paths []string }

func (u *messagesUpstream) Do(_ context.Context, path string, _ []byte) (*UpstreamResponse, error) {
	u.paths = append(u.paths, path)
	body := `{"type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":3,"cache_read_input_tokens":4,"output_tokens":2}}`
	return &UpstreamResponse{Status: 200, Headers: map[string]string{"content-type": "application/json"}, Body: []byte(body)}, nil
}

// An Anthropic request is recorded and replayed as a chat request of its own key space, and its
// startup probe goes to the _startup fixture.
func TestMessagesRecordReplay(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	probe := []byte(`{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"Say 'ok'"}]}`)
	body, _ := json.Marshal(map[string]any{"model": "m", "max_tokens": 9, "messages": []any{map[string]any{"role": "user", "content": "about " + u1}}})
	up := &messagesUpstream{}
	var recorded string
	for _, mode := range []Mode{ModeRecord, ModeReplay} {
		h := newHarness(t, store, mode, up)
		h.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
		h.ctl("/_ctl/server-start", map[string]string{})
		if status, out := h.post("/v1/messages", probe); status != 200 {
			t.Fatalf("%s probe: %d %s", mode, status, out)
		}
		h.ctl("/_ctl/step", map[string]string{"name": "retain"})
		status, out := h.post("/v1/messages", body)
		if mode == ModeRecord {
			recorded = out
		}
		if status != 200 || out != recorded {
			t.Fatalf("%s: %d %s", mode, status, out)
		}
		log := h.p.Log()
		if len(log) != 2 || log[0].Step != StepStartup || log[1].Step != "retain" || log[1].Endpoint != "chat" ||
			log[1].Usage == nil || log[1].Usage.PromptTokens != 7 || log[1].Usage.CompletionTokens != 2 {
			t.Fatalf("%s: log %+v", mode, log)
		}
	}
	if len(up.paths) != 2 || up.paths[0] != "/messages" || up.paths[1] != "/messages" {
		t.Fatalf("upstream paths %v", up.paths)
	}
	chat, err := CanonicalChat(body)
	if err != nil {
		t.Fatal(err)
	}
	if messages, err := CanonicalMessages(body); err != nil || messages.Key == chat.Key {
		t.Fatalf("messages and chat share a key (%v)", err)
	}
}

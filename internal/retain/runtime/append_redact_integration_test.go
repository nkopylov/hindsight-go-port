//go:build integration

package runtime_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
)

// TestAppendUnderRedactionUpstream ports test_append_under_redaction_keeps_the_stored_body
// (upstream a047b408e, #7269).
func TestAppendUnderRedactionUpstream(t *testing.T) {
	for _, split := range []bool{false, true} {
		env := []string{}
		name := "unsplit"
		if split {
			env, name = append(env, "HINDSIGHT_API_RETAIN_BATCH_TOKENS=300"), "split"
		}
		a := openAppendEnv(t, env...)
		for _, shape := range []string{"text", "json"} {
			t.Run(name+"/"+shape, func(t *testing.T) {
				ctx := context.Background()
				rc := &engine.RequestContext{Internal: true}
				bankID := a.bank("md-append-" + name + "-" + shape)
				docID := "append-under-redaction"
				oldSecret, newSecret := "ghp_"+strings.Repeat("O", 36), "xoxb-"+strings.Repeat("N", 20)
				padding := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 100)
				part := func(texts ...string) string {
					if shape == "text" {
						return strings.Join(texts, "\n")
					}
					turns := make([]map[string]string, len(texts))
					for i, s := range texts {
						turns[i] = map[string]string{"role": "user", "content": s}
					}
					b, _ := json.Marshal(turns)
					return string(b)
				}
				if err := a.retain(bankID, pipeline.Item(toOrdered(cfg("content", part("old token "+oldSecret), "document_id", docID)))); err != nil {
					t.Fatal(err)
				}
				policy, err := pyjson.LoadsString(`{"memory_defense": {"enabled": true, "rules": [{"on": "sensitive_data", "action": "redact"}]}}`)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := banks.New(a.e).UpdateConfig(ctx, rc, bankID, policy.(*pyjson.OrderedMap)); err != nil {
					t.Fatal(err)
				}
				tail := part("new token "+newSecret, padding, padding)
				if err := a.retain(bankID, pipeline.Item(toOrdered(cfg("content", tail, "document_id", docID, "update_mode", "append")))); err != nil {
					t.Fatal(err)
				}
				text := a.originalTextOrEmpty(bankID, docID)
				switch {
				case !strings.Contains(text, oldSecret):
					t.Fatal("the stored part of the document was rewritten")
				case strings.Contains(text, newSecret):
					t.Fatal("the appended part leaked the new token")
				case !strings.Contains(text, "[REDACTED:slack_token]"):
					t.Fatal("no redaction marker")
				case strings.Count(text, "The quick brown fox") != 200:
					t.Fatalf("the appended content was lost: %d", strings.Count(text, "The quick brown fox"))
				}
			})
		}
	}
}

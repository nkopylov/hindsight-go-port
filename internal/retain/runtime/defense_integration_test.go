//go:build integration

package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
)

func (a *appendEnv) jsonRows(sql string, args ...any) []map[string]any {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(context.Background(), strings.ReplaceAll(sql, "@", appendSchema+"."), args...)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			a.t.Fatal(err)
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func TestMemoryDefense(t *testing.T) {
	a := openAppendEnv(t)
	logger := audit.NewLogger(a.e)
	a.rt.Pipeline.Audit = logger
	ghp, ant := "ghp_"+strings.Repeat("A", 36), "sk-ant-"+strings.Repeat("B", 40)
	open := func(name, action string) string {
		bankID := a.bank(name)
		for _, sql := range []string{"DELETE FROM @async_operations WHERE bank_id = $1", "DELETE FROM @audit_log WHERE bank_id = $1", "DELETE FROM @webhooks WHERE bank_id = $1"} {
			a.exec(sql, bankID)
		}
		a.exec("INSERT INTO @banks (bank_id, name, config) VALUES ($1, $1, $2::jsonb)", bankID,
			`{"audit_log_enabled": true, "memory_defense": {"enabled": true, "rules": [{"on": "sensitive_data", "action": "`+action+`"}]}}`)
		a.exec("INSERT INTO @webhooks (bank_id, url, event_types, enabled) VALUES ($1, 'http://127.0.0.1:1/', '{memory_defense.triggered}', true)", bankID)
		return bankID
	}
	retain := func(bankID string, items ...pipeline.Item) (entry.Result, error) {
		return a.entry.RetainBatchAsync(context.Background(), entry.Request{BankID: bankID, Items: items, RC: &engine.RequestContext{}})
	}
	events := func(bankID string) []map[string]any {
		return a.jsonRows("SELECT task_payload->>'payload' FROM @async_operations WHERE bank_id = $1 AND operation_type = 'webhook_delivery' ORDER BY task_payload->>'payload'::text", bankID)
	}

	t.Run("blocked items keep their slots", func(t *testing.T) {
		bankID := open("test_defense_mixed", "block")
		res, err := retain(bankID, item("content", "key="+ghp, "document_id", "doc-a"), item("content", "Alice lives in Paris.", "document_id", "doc-a"),
			item("content", "key="+ant, "document_id", "doc-b"), item("content", "Bob enjoys hiking.", "document_id", "doc-b"))
		if err != nil {
			t.Fatal(err)
		}
		if n := len(res.MemoryIDs); n != 4 || len(res.MemoryIDs[0]) != 0 || len(res.MemoryIDs[1]) == 0 || len(res.MemoryIDs[2]) != 0 || len(res.MemoryIDs[3]) == 0 {
			t.Errorf("memory ids %v", res.MemoryIDs)
		}
		if text := a.originalText(bankID, "doc-a"); text != "Alice lives in Paris." {
			t.Errorf("stored body %q", text)
		}
		byDoc := map[any]map[string]any{}
		for _, e := range events(bankID) {
			d := e["data"].(map[string]any)
			byDoc[d["document_id"]] = d
			if e["status"] != "block" || e["event"] != "memory_defense.triggered" {
				t.Errorf("event %v", e)
			}
		}
		want := map[string]any{"action": "block", "detector": "sensitive_data", "document_id": "doc-a", "matched_types": []any{"github_token"},
			"message": "Sensitive data pattern matched: github_token", "hits": []any{map[string]any{"detector": "github_token", "preview": "ghp_...AAAA"}}}
		if len(byDoc) != 2 || !reflect.DeepEqual(byDoc["doc-a"], want) {
			t.Errorf("events %v\nwant doc-a %v", byDoc, want)
		}
		logger.Drain()
		rows := a.jsonRows("SELECT (to_jsonb(l) - 'id')::text FROM @audit_log l WHERE bank_id = $1 AND metadata->>'document_id' = 'doc-a'", bankID)
		delete(want, "hits")
		if len(rows) != 1 || rows[0]["action"] != "memory_defense" || rows[0]["transport"] != "system" || rows[0]["started_at"] != rows[0]["ended_at"] ||
			!reflect.DeepEqual(rows[0]["metadata"], want) {
			t.Errorf("audit rows %v", rows)
		}
	})

	t.Run("redacted text is what is stored", func(t *testing.T) {
		bankID := open("test_defense_redact", "redact")
		if _, err := retain(bankID, item("content", "Alice keeps "+ghp+" in a drawer.", "document_id", "doc")); err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{a.originalText(bankID, "doc"), a.unitTexts(bankID, "doc")} {
			if strings.Contains(text, ghp) || !strings.Contains(text, "[REDACTED:github_token]") {
				t.Errorf("stored %q", text)
			}
		}
	})

	t.Run("redacts the body of a split document", func(t *testing.T) {
		bankID := open("test_defense_split", "redact")
		body := strings.Repeat("Alice walked along the river and counted the boats. ", 3500) + "Her key is " + ghp + "."
		if _, err := retain(bankID, item("content", body, "document_id", "doc")); err != nil {
			t.Fatal(err)
		}
		if text := a.originalText(bankID, "doc"); strings.Contains(text, ghp) || !strings.Contains(text, "[REDACTED:github_token]") {
			t.Errorf("stored body of %d characters keeps the key", len(text))
		}
	})

	t.Run("all blocked", func(t *testing.T) {
		bankID := open("test_defense_all", "block")
		_, err := retain(bankID, item("content", "key="+ghp, "document_id", "doc"), item("content", "key="+ant, "document_id", "doc"))
		var blocked *pipeline.MemoryDefenseAllBlockedError
		if !errors.As(err, &blocked) || err.Error() != "all 2 items blocked by Memory Defense policy" || blocked.Violations[1].Index != 1 {
			t.Fatalf("err %v", err)
		}
		if n := a.jsonRows("SELECT to_jsonb(d)::text FROM @documents d WHERE bank_id = $1", bankID); len(n) != 0 {
			t.Errorf("documents %v", n)
		}
	})

	t.Run("a policy that does not parse fails the retain", func(t *testing.T) {
		bankID := open("test_defense_malformed", "shred")
		if _, err := retain(bankID, item("content", "Alice lives in Paris.", "document_id", "doc")); err == nil || !strings.Contains(err.Error(), "invalid action 'shred'") {
			t.Fatalf("err %v", err)
		}
	})
}

func (a *appendEnv) exec(sql string, args ...any) {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), strings.ReplaceAll(sql, "@", appendSchema+"."), args...); err != nil {
		a.t.Fatalf("%s: %v", sql, err)
	}
}

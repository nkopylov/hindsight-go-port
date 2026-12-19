//go:build integration

package runtime_test

import (
	"context"
	"testing"
)

// deadlockOnce makes the first memory_units insert of bankID fail as a deadlock victim (40P01).
func (a *appendEnv) deadlockOnce(bankID string) {
	a.exec(`CREATE SEQUENCE IF NOT EXISTS ` + appendSchema + `.deadlock_once`)
	a.exec(`ALTER SEQUENCE ` + appendSchema + `.deadlock_once RESTART WITH 1`)
	a.exec(`CREATE OR REPLACE FUNCTION ` + appendSchema + `.deadlock_once() RETURNS trigger AS $$
		BEGIN
			IF NEW.bank_id = '` + bankID + `' AND nextval('` + appendSchema + `.deadlock_once') = 1 THEN
				RAISE EXCEPTION 'deadlock detected' USING ERRCODE = '40P01';
			END IF;
			RETURN NEW;
		END $$ LANGUAGE plpgsql`)
	a.exec(`CREATE OR REPLACE TRIGGER deadlock_once BEFORE INSERT ON ` + appendSchema + `.memory_units
		FOR EACH ROW EXECUTE FUNCTION ` + appendSchema + `.deadlock_once()`)
	a.t.Cleanup(func() { a.exec(`DROP TRIGGER IF EXISTS deadlock_once ON ` + appendSchema + `.memory_units`) })
}

func (a *appendEnv) deadlockFired() bool {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	var n int64
	if err := c.QueryRow(context.Background(), `SELECT last_value FROM `+appendSchema+`.deadlock_once`).Scan(&n); err != nil {
		a.t.Fatal(err)
	}
	return n >= 2
}

// TestWriteDeadlockRetryUpstream ports test_retain_write_deadlock_retry.py (bff870f88).
func TestWriteDeadlockRetryUpstream(t *testing.T) {
	a := openAppendEnv(t)

	t.Run("test_new_document_write_deadlock_reuses_extraction", func(t *testing.T) {
		bankID := a.bank("test-7218-new")
		body := "Alice moved to Berlin in 2021. She works at Acme as a data engineer."
		a.deadlockOnce(bankID)
		seen := len(a.mock().MockCalls())
		if err := a.retain(bankID, item("content", body, "document_id", "doc")); err != nil {
			t.Fatal(err)
		}
		if n := len(a.extractionPrompts(seen)); n != 1 || !a.deadlockFired() {
			t.Fatalf("%d extractions (deadlock fired %v), want 1 after a retried write", n, a.deadlockFired())
		}
		if got := a.originalText(bankID, "doc"); got != body {
			t.Fatalf("original_text %q", got)
		}
		if a.unitTexts(bankID, "doc") == "" {
			t.Fatal("no memory units stored")
		}
	})

	t.Run("test_changed_document_write_deadlock_reuses_extraction", func(t *testing.T) {
		bankID := a.bank("test-7218-changed")
		first := "Alice moved to Berlin in 2021.\n\nShe works at Acme as a data engineer."
		second := first + "\n\nIn 2024 she joined Globex as a staff engineer."
		if err := a.retain(bankID, item("content", first, "document_id", "doc")); err != nil {
			t.Fatal(err)
		}
		a.deadlockOnce(bankID)
		seen := len(a.mock().MockCalls())
		if err := a.retain(bankID, item("content", second, "document_id", "doc")); err != nil {
			t.Fatal(err)
		}
		if n := len(a.extractionPrompts(seen)); n != 1 || !a.deadlockFired() {
			t.Fatalf("%d extractions (deadlock fired %v), want 1 after a retried write", n, a.deadlockFired())
		}
		if got := a.originalText(bankID, "doc"); got != second {
			t.Fatalf("original_text %q", got)
		}
		if a.unitTexts(bankID, "doc") == "" {
			t.Fatal("no memory units stored")
		}
	})
}

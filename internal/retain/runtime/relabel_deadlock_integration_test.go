//go:build integration

package runtime_test

import (
	"context"
	"testing"
)

// TestMetadataOnlyReRetainRetriesTransientDeadlock ports
// test_bank_lifecycle_deadlock_retry.py::test_metadata_only_re_retain_retries_transient_deadlock:
// re-retaining an unchanged document survives a deadlock in its relabel transaction (injected
// once by a trigger on the document write that opens it), which is retried whole.
func TestMetadataOnlyReRetainRetriesTransientDeadlock(t *testing.T) {
	a := openAppendEnv(t)
	ctx := context.Background()
	exec := func(q string) {
		t.Helper()
		c, err := a.e.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	b := a.bank("test-deadlock-relabel")
	retain := func() {
		t.Helper()
		if err := a.retain(b, item("content", "Alice moved to Berlin in 2021.", "document_id", "doc-1")); err != nil {
			t.Fatal(err)
		}
	}
	retain()
	exec(`CREATE SEQUENCE ` + appendSchema + `.relabel_calls`)
	exec(`CREATE FUNCTION ` + appendSchema + `.relabel_deadlock() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('` + appendSchema + `.relabel_calls') = 1 THEN
				RAISE EXCEPTION 'deadlock detected' USING ERRCODE = '40P01';
			END IF;
			RETURN NULL;
		END $$`)
	exec(`CREATE TRIGGER relabel_deadlock BEFORE UPDATE ON ` + appendSchema + `.documents FOR EACH STATEMENT EXECUTE FUNCTION ` + appendSchema + `.relabel_deadlock()`)
	defer func() {
		exec(`DROP TRIGGER relabel_deadlock ON ` + appendSchema + `.documents`)
		exec(`DROP FUNCTION ` + appendSchema + `.relabel_deadlock()`)
		exec(`DROP SEQUENCE ` + appendSchema + `.relabel_calls`)
	}()
	retain()
	c, err := a.e.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	var calls int64
	if err := c.QueryRow(ctx, `SELECT last_value FROM `+appendSchema+`.relabel_calls`).Scan(&calls); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("the relabel transaction wrote the document %d times, want one deadlock and one retry", calls)
	}
}

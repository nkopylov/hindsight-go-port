package dump

import (
	"context"
	"strings"
	"testing"
)

// TestClaimOrderTiesAsSet is the F10 rule of DV4-3: batch children share created_at, so the claim
// SQL takes them in heap order. Claiming and finishing them in opposite orders under one frozen time
// (and so leaving opposite heap orders) must give the same async_operations dump.
func TestClaimOrderTiesAsSet(t *testing.T) {
	cfg := repoConfig(t)
	ctx := context.Background()
	const seed = `
INSERT INTO public.banks (bank_id, name, created_at, updated_at) VALUES ('alpha', 'alpha', '2026-03-01 09:00:00+00', '2026-03-01 09:00:00+00');
INSERT INTO public.async_operations (bank_id, operation_type, status, created_at, updated_at, result_metadata, task_payload, serialization_key)
SELECT 'alpha', 'batch_retain', 'pending', '2026-03-01 09:00:01+00', '2026-03-01 09:00:01+00', '{"is_parent": true}', NULL, NULL;
INSERT INTO public.async_operations (bank_id, operation_type, status, created_at, updated_at, result_metadata, task_payload, serialization_key)
SELECT 'alpha', 'retain', 'pending', '2026-03-01 09:00:01+00', '2026-03-01 09:00:01+00',
       jsonb_build_object('document_id', d), jsonb_build_object('document_id', d), d
FROM unnest(ARRAY['doc-a', 'doc-b', 'doc-c']) AS d;`
	claim := func(doc string) string {
		return `UPDATE public.async_operations SET status = 'processing', worker_id = 'w1', claimed_at = '2026-03-01 09:00:05+00',
			updated_at = '2026-03-01 09:00:05+00' WHERE serialization_key = '` + doc + `';
		UPDATE public.async_operations SET status = 'completed', completed_at = '2026-03-01 09:00:05+00',
			updated_at = '2026-03-01 09:00:05+00' WHERE serialization_key = '` + doc + `';`
	}
	run := func(order ...string) (string, []string) {
		conn := newDB(t)
		if _, err := conn.Exec(ctx, seed); err != nil {
			t.Fatal(err)
		}
		for _, d := range order {
			if _, err := conn.Exec(ctx, claim(d)); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := conn.Query(ctx, `SELECT serialization_key FROM public.async_operations
			WHERE operation_type = 'retain' AND created_at = '2026-03-01 09:00:01+00'`)
		if err != nil {
			t.Fatal(err)
		}
		var heap []string
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				t.Fatal(err)
			}
			heap = append(heap, k)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		res, err := Dump(ctx, conn, Options{Schema: "public", T0: testT0, Config: cfg})
		if err != nil {
			t.Fatal(err)
		}
		return render(t, res), heap
	}
	a, heapA := run("doc-a", "doc-b", "doc-c")
	b, heapB := run("doc-c", "doc-b", "doc-a")
	if strings.Join(heapA, ",") == strings.Join(heapB, ",") {
		t.Fatalf("heap order %v in both databases: the test needs opposite orders", heapA)
	}
	if a != b {
		t.Errorf("claim order of tied rows leaks into the dump: %s", firstDiff(a, b))
	}
	if !strings.Contains(a, `"claimed_at":"T0+5.000000"`) {
		t.Errorf("claimed rows missing from the dump:\n%s", a)
	}
}

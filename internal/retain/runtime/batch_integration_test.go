//go:build integration

package runtime_test

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
)

func TestBatchOperation(t *testing.T) {
	a := openAppendEnv(t)
	bankID, id := a.bank("batch_operation"), "0d9c1c52-6f0b-4a53-9c1e-9f3c1c0b7a11"
	a.exec(`INSERT INTO @banks (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, bankID)
	a.exec(`INSERT INTO @async_operations (operation_id, bank_id, operation_type, status, result_metadata)
		VALUES ($1, $2, 'retain', 'processing', '{"items_count": 1}')`, id, bankID)
	ctx := fq.WithSchema(context.Background(), appendSchema)
	op := store.Operation{Store: a.rt.Pipeline.Store, ID: id}
	state := func(batch string) *pyjson.OrderedMap {
		m := pyjson.NewOrderedMap()
		m.Set("batch_id", batch)
		m.Set("chunk_count", 1)
		return m
	}
	stored := func(key string) string {
		t.Helper()
		m, err := op.Batch(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if m == nil {
			return ""
		}
		v, _ := m.Get("batch_id")
		return v.(string)
	}
	for _, err := range []error{op.SaveBatch(ctx, "k1", state("b1")), op.SaveBatch(ctx, "k2", state("b2"))} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if stored("k1") != "b1" || stored("k2") != "b2" || stored("k3") != "" {
		t.Errorf("batches %q %q %q", stored("k1"), stored("k2"), stored("k3"))
	}
	var failures operations.RetainExtractionErrors
	failures.Add("chunk_0: missing batch result")
	if err := op.ForgetBatch(ctx, "k1"); err != nil {
		t.Fatal(err)
	}
	if err := op.SaveExtractionErrors(ctx, failures); err != nil {
		t.Fatal(err)
	}
	c, err := a.e.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	var same bool
	if err := c.QueryRow(ctx, `SELECT result_metadata = '{"items_count": 1, "batch_id": "b2", "chunk_count": 1, "batches": {"k2": {"batch_id": "b2", "chunk_count": 1}},
		"extraction_errors_count": 1, "extraction_errors_sample": ["chunk_0: missing batch result"]}'::jsonb FROM `+appendSchema+`.async_operations WHERE operation_id = $1`, id).Scan(&same); err != nil {
		t.Fatal(err)
	}
	if !same {
		var text string
		_ = c.QueryRow(ctx, `SELECT result_metadata::text FROM `+appendSchema+`.async_operations WHERE operation_id = $1`, id).Scan(&text)
		t.Errorf("result_metadata %s", text)
	}
}

//go:build integration

package transfer

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
)

// A retried restore replaces the bank its first attempt left half restored, and only that one.
func TestRetriedRestore(t *testing.T) {
	v := openEnv(t)
	ctx := context.Background()
	archive := v.export("go", "export_bank", with(all(true), "include_history", false))
	restore := func(op string) error {
		_, err := v.svc.ImportBank(ctx, bytes.NewReader(archive), int64(len(archive)), "half", Scope{Data: true, BankConfig: true}, op)
		return err
	}
	begin := func() string {
		op := ids.NewUUID().String()
		v.exec("INSERT INTO "+itSchema+".async_operations (operation_id, bank_id, operation_type, status) VALUES ($1, 'bystander', 'import_bank', 'processing')", op)
		return op
	}
	op := begin()
	v.check(restore(op))
	v.exec("DELETE FROM " + itSchema + ".documents WHERE bank_id = 'half' AND id LIKE 'bulk%'")
	v.check(restore(op))
	if n := len(v.records("SELECT id FROM " + itSchema + ".documents WHERE bank_id = 'half'")); n != 123 {
		t.Errorf("the retry left %d documents", n)
	}
	var refused *BankRestoreRefusedError
	if err := restore(begin()); !errors.As(err, &refused) || !tasks.IsNonRetryable(err) {
		t.Errorf("another operation's restore: %v", err)
	}
	v.exec("UPDATE " + itSchema + ".banks SET internal_id = gen_random_uuid() WHERE bank_id = 'half'")
	if err := restore(op); !errors.As(err, &refused) {
		t.Errorf("a bank recreated under the name: %v", err)
	}
}

// Nothing is left stored of an export that fails.
func TestFailedExportStoresNothing(t *testing.T) {
	v := openEnv(t)
	if _, f := v.run("go", "none", "export_bank", all(true)); f.Error != "Bank 'none' not found" {
		t.Errorf("got %+v", f)
	}
	if keys := v.records("SELECT storage_key FROM " + itSchema + ".file_storage WHERE storage_key LIKE '%/exports/%'"); len(keys) > 0 {
		t.Errorf("stored: %v", keys)
	}
}

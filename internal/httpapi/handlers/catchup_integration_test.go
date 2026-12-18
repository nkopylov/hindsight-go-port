//go:build integration

package handlers

import (
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
)

func newCatchupRig(t *testing.T) (*webhookRig, string) {
	t.Helper()
	r := newWebhookRig(t, webhookDB(t))
	bank := newBankID("l5")
	if st, body := r.do("PUT", "/v1/default/banks/"+bank, map[string]any{}); st != 200 {
		t.Fatalf("create bank: %d %v", st, body)
	}
	return r, bank
}

// Upstream test_operation_status.py::test_operations_report_start_and_end (651d57f60).
func TestOperationsReportStartAndEnd(t *testing.T) {
	r, bank := newCatchupRig(t)
	ops := fq.TableExplicit("async_operations", webhookTenant)
	claimed := time.Date(2026, 1, 15, 10, 31, 0, 0, time.UTC)
	ended := time.Date(2026, 1, 15, 10, 33, 0, 0, time.UTC)

	done := ids.NewUUID()
	r.exec(`INSERT INTO `+ops+` (operation_id, bank_id, operation_type, status, claimed_at, completed_at)
		VALUES ($1, $2, 'consolidation', 'completed', $3, $4)`, done, bank, claimed, ended)
	queued := ids.NewUUID()
	r.exec(`INSERT INTO `+ops+` (operation_id, bank_id, operation_type, status) VALUES ($1, $2, 'retain', 'pending')`, queued, bank)
	parent := ids.NewUUID()
	r.exec(`INSERT INTO `+ops+` (operation_id, bank_id, operation_type, status, result_metadata)
		VALUES ($1, $2, 'batch_retain', 'processing', '{"is_parent": true}'::jsonb)`, parent, bank)
	for _, off := range []int{5, 2} {
		r.exec(`INSERT INTO `+ops+` (operation_id, bank_id, operation_type, status, result_metadata, claimed_at)
			VALUES ($1, $2, 'retain', 'processing', $3::jsonb, $4)`, ids.NewUUID(), bank,
			`{"parent_operation_id": "`+parent.String()+`"}`, claimed.Add(time.Duration(off)*time.Minute))
	}

	st, body := r.do("GET", "/v1/default/banks/"+bank+"/operations", nil)
	if st != 200 {
		t.Fatalf("list: %d %v", st, body)
	}
	byID := map[string]map[string]any{}
	for _, o := range body["operations"].([]any) {
		m := o.(map[string]any)
		byID[m["id"].(string)] = m
	}
	at := func(s any) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s.(string))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := byID[done.String()]; !at(got["started_at"]).Equal(claimed) || !at(got["completed_at"]).Equal(ended) {
		t.Errorf("done in list: %v", got)
	}
	if got := byID[queued.String()]; got["started_at"] != nil || got["completed_at"] != nil {
		t.Errorf("queued in list: %v", got)
	}
	if got := byID[parent.String()]; got["started_at"] != nil {
		t.Errorf("parent in list: %v", got)
	}

	_, one := r.do("GET", "/v1/default/banks/"+bank+"/operations/"+done.String(), nil)
	if !at(one["started_at"]).Equal(claimed) || !at(one["completed_at"]).Equal(ended) {
		t.Errorf("done single read: %v", one)
	}
	_, one = r.do("GET", "/v1/default/banks/"+bank+"/operations/"+queued.String(), nil)
	if one["started_at"] != nil {
		t.Errorf("queued single read: %v", one)
	}
	_, one = r.do("GET", "/v1/default/banks/"+bank+"/operations/"+parent.String(), nil)
	if !at(one["started_at"]).Equal(claimed.Add(2 * time.Minute)) {
		t.Errorf("parent single read: %v", one)
	}
}

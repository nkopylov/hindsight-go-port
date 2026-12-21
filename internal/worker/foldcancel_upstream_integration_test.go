//go:build integration

package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
)

// TestFoldMemberCancelUpstream ports test_fold_member_cancel.py (upstream d61be0d44, #7449): cancelling
// one member of a folded retain requeues the others, and the survivor then stores only its own turn.
func TestFoldMemberCancelUpstream(t *testing.T) {
	for _, cancelled := range []string{"primary", "peer"} {
		t.Run("test_cancelling_one_fold_member_requeues_the_others/"+cancelled, func(t *testing.T) {
			ctx := fq.WithSchema(context.Background(), retainWebhookSchema)
			w := openRetainWebhookEnv(t, "fold-cancel-"+cancelled)
			table := retainWebhookSchema + ".async_operations"
			doc := "conversation"
			item := func(text string) *pyjson.OrderedMap {
				m := docItem(text, doc)
				m.Set("update_mode", "append")
				return m
			}
			payload := func(op string, items ...any) *pyjson.OrderedMap {
				p := pyjson.NewOrderedMap()
				p.Set("type", "batch_retain")
				p.Set("operation_id", op)
				p.Set("bank_id", w.bankID)
				p.Set("contents", items)
				return p
			}
			primary, peer := ids.NewUUID().String(), ids.NewUUID().String()
			texts := map[string]string{primary: "TURN_B Alice moved to Berlin.", peer: "TURN_C Bob moved to Paris."}
			for _, op := range []string{primary, peer} {
				b, err := pyjson.Dumps(payload(op, item(texts[op])), pyjson.Options{})
				if err != nil {
					t.Fatal(err)
				}
				w.exec(`INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload, worker_id, claimed_at)
					VALUES ($1, $2, 'retain', 'processing', $3::jsonb, 'w-fold-cancel', now())`, op, w.bankID, b)
			}
			fold := payload(primary, item(texts[primary]), item(texts[peer]))
			var members []any
			for _, op := range []string{primary, peer} {
				m := pyjson.NewOrderedMap()
				m.Set("operation_id", op)
				m.Set("items_count", 1)
				members = append(members, m)
			}
			fold.Set("_fold_members", members)
			target, survivor := primary, peer
			if cancelled == "peer" {
				target, survivor = peer, primary
			}
			w.exec(`UPDATE `+table+` SET status = 'cancelled' WHERE operation_id = $1`, target)

			x := &Executor{Engine: w.e, Banks: banks.New(w.e), Retain: w.entry}
			p, err := New(w.e, "w-fold-cancel", x.Execute)
			if err != nil {
				t.Fatal(err)
			}
			p.Schema = retainWebhookSchema
			task := &Task{OperationID: primary, OperationType: "retain", BankID: w.bankID, Schema: retainWebhookSchema,
				Payload: fold, Folded: []string{peer}}
			var d *tasks.DeferOperation
			if err := x.Execute(ctx, task); !errors.As(err, &d) {
				t.Fatalf("fold with a cancelled member returned %v, want a DeferOperation", err)
			}
			p.run(ctx, task)
			status := func(op string) string {
				return w.strings(`SELECT status FROM `+table+` WHERE operation_id = $1`, op)[0]
			}
			if s := status(target); s != "cancelled" {
				t.Fatalf("cancelled member is %s", s)
			}
			if s := status(survivor); s != "pending" {
				t.Fatalf("live member is %s, want pending", s)
			}

			w.exec(`UPDATE `+table+` SET status = 'processing' WHERE operation_id = $1`, survivor)
			b := w.strings(`SELECT task_payload::text FROM `+table+` WHERE operation_id = $1`, survivor)[0]
			p.run(ctx, &Task{OperationID: survivor, OperationType: "retain", BankID: w.bankID, Schema: retainWebhookSchema,
				Payload: w.loads(b)})
			if s := status(survivor); s != "completed" {
				t.Fatalf("survivor is %s after its own run", s)
			}
			text := w.strings(`SELECT original_text FROM `+retainWebhookSchema+`.documents WHERE bank_id = $1 AND id = $2`, w.bankID, doc)[0]
			if !strings.Contains(text, texts[survivor]) || strings.Contains(text, texts[target]) {
				t.Fatalf("document text %q", text)
			}
		})
	}
}

//go:build integration

package handlers

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

func (r *webhookRig) count(sql string, args ...any) int {
	r.t.Helper()
	c, err := r.pool.Acquire(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	var n int
	if err := c.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (r *webhookRig) engine() *engine.Engine {
	r.t.Helper()
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=mock"})
	if err != nil {
		r.t.Fatal(err)
	}
	return engine.New(cfg, r.pool, tenantAuth{schema: webhookTenant}, clock.Real{})
}

// bulkDocument is a document with one consolidated world fact; it returns the fact's id.
func (r *webhookRig) bulkDocument(bank, docID string) uuid.UUID {
	unit := ids.NewUUID()
	r.exec(`INSERT INTO `+fq.StoreTableExplicit("documents", webhookTenant)+` (id, bank_id, tags) VALUES ($1, $2, '{}')`, docID, bank)
	r.exec(`INSERT INTO `+fq.StoreTableExplicit("memory_units", webhookTenant)+` (id, bank_id, document_id, text, fact_type, consolidated_at)
		VALUES ($1, $2, $3, $4, 'world', now())`, unit, bank, docID, "fact of "+docID)
	return unit
}

func (r *webhookRig) seedIssueCase(bank string) {
	a, b, c := r.bulkDocument(bank, "A"), r.bulkDocument(bank, "B"), r.bulkDocument(bank, "C")
	mu := fq.StoreTableExplicit("memory_units", webhookTenant)
	r.exec(`INSERT INTO `+mu+` (bank_id, text, fact_type, source_memory_ids) VALUES ($1, 'obs', 'observation', $2::uuid[])`, bank, []string{a.String(), b.String(), c.String()})
	r.exec(`INSERT INTO `+mu+` (bank_id, text, fact_type, source_memory_ids) VALUES ($1, 'obs', 'observation', $2::uuid[])`, bank, []string{a.String(), c.String()})
}

var issueCountsJSON = map[string]any{"documents": float64(2), "memory_units": float64(2), "observations": float64(2), "sources_requeued": float64(1)}

// Upstream test_bulk_document_delete.py::test_http_dry_run_and_async_delete, the operation run by
// the worker's delete_documents handler.
func TestBulkDocumentDeleteHTTP(t *testing.T) {
	r, bank := newCatchupRig(t)
	r.seedIssueCase(bank)
	url := "/v1/default/banks/" + bank + "/documents/delete"

	st, body := r.do("POST", url, map[string]any{"document_ids": []string{"A", "B"}, "dry_run": true})
	if want := map[string]any{"dry_run": true, "counts": issueCountsJSON, "operation_id": nil}; st != 200 || !reflect.DeepEqual(body, want) {
		t.Fatalf("dry run: %d %v", st, body)
	}
	for _, empty := range []map[string]any{{"dry_run": true}, {"tags": []string{}, "metadata": map[string]string{}}} {
		st, body = r.do("POST", url, empty)
		if st != 422 || body["detail"] != "Select documents by document_ids, id_prefix, tags or metadata" {
			t.Errorf("empty selector %v: %d %v", empty, st, body)
		}
	}
	if st, body = r.do("POST", "/v1/default/banks/no-such-bank/documents/delete", map[string]any{"document_ids": []string{"A"}}); st != 404 || body["detail"] != "Bank 'no-such-bank' not found" {
		t.Errorf("missing bank: %d %v", st, body)
	}

	st, body = r.do("POST", url, map[string]any{"document_ids": []string{"A", "B"}})
	opID, _ := body["operation_id"].(string)
	if st != 200 || body["dry_run"] != false || body["counts"] != nil || opID == "" {
		t.Fatalf("run: %d %v", st, body)
	}
	e := r.engine()
	ctx := fq.WithSchema(context.Background(), webhookTenant)
	c, err := r.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var payload string
	err = c.QueryRow(ctx, `SELECT task_payload::text FROM `+fq.TableExplicit("async_operations", webhookTenant)+` WHERE operation_id = $1 AND operation_type = 'delete_documents'`, opID).Scan(&payload)
	c.Release()
	if err != nil {
		t.Fatal(err)
	}
	p, err := pyjson.LoadsString(payload)
	if err != nil {
		t.Fatal(err)
	}
	x := &worker.Executor{Engine: e, Banks: banks.New(e)}
	if err := x.Execute(ctx, &worker.Task{OperationID: opID, OperationType: "delete_documents", BankID: bank, Schema: webhookTenant, Payload: p.(*pyjson.OrderedMap)}); err != nil {
		t.Fatal(err)
	}
	st, body = r.do("GET", "/v1/default/banks/"+bank+"/operations/"+opID, nil)
	md, _ := body["result_metadata"].(map[string]any)
	if st != 200 || body["status"] != "completed" || md["documents_selected"] != float64(2) {
		t.Fatalf("operation: %d %v", st, body)
	}
	for k, v := range issueCountsJSON {
		if md[k] != v {
			t.Errorf("result_metadata[%s] = %v, want %v", k, md[k], v)
		}
	}
	_, body = r.do("GET", "/v1/default/banks/"+bank+"/documents", nil)
	if got := itemIDs(body); !reflect.DeepEqual(got, []string{"C"}) {
		t.Errorf("documents left %v", got)
	}
}

// Upstream test_memory_curation.py::TestBulkInvalidate over HTTP; the revert is in the curation package.
func TestBulkInvalidateHTTP(t *testing.T) {
	r, bank := newCatchupRig(t)
	cause, effect := r.bulkDocument(bank, "d1"), r.bulkDocument(bank, "d2")
	archived := r.bulkDocument(bank, "d3")
	obs := ids.NewUUID()
	r.exec(`INSERT INTO `+fq.StoreTableExplicit("memory_units", webhookTenant)+` (id, bank_id, text, fact_type, source_memory_ids) VALUES ($1, $2, 'obs', 'observation', $3::uuid[])`,
		obs, bank, []string{effect.String()})
	r.exec(`INSERT INTO `+fq.StoreTableExplicit("memory_links", webhookTenant)+` (from_unit_id, to_unit_id, link_type, weight, bank_id) VALUES ($1, $2, 'caused_by', 0.8, $3)`, effect, cause, bank)
	if st, body := r.do("PATCH", "/v1/default/banks/"+bank+"/memories/"+archived.String(), map[string]any{"state": "invalidated"}); st != 200 {
		t.Fatalf("archive: %d %v", st, body)
	}
	missing := ids.NewUUID()
	url := "/v1/default/banks/" + bank + "/memories/invalidate"
	st, body := r.do("POST", url, map[string]any{"reason": "cleanup", "memory_ids": []string{
		cause.String(), effect.String(), strings.ToUpper(effect.String()), archived.String(), obs.String(), missing.String()}})
	want := []any{
		map[string]any{"memory_id": cause.String(), "status": "invalidated"},
		map[string]any{"memory_id": effect.String(), "status": "invalidated"},
		map[string]any{"memory_id": archived.String(), "status": "already_invalidated"},
		map[string]any{"memory_id": obs.String(), "status": "not_curatable"},
		map[string]any{"memory_id": missing.String(), "status": "not_found"},
	}
	if st != 200 || !reflect.DeepEqual(body["results"], want) {
		t.Fatalf("%d %v", st, body)
	}
	arch := fq.StoreTableExplicit("invalidated_memory_units", webhookTenant)
	for _, id := range []uuid.UUID{cause, effect} {
		if n := r.count(`SELECT count(*) FROM `+arch+` WHERE id = $1 AND invalidation_reason = 'cleanup'
			AND causal_links @> jsonb_build_array(jsonb_build_object('from_unit_id', $2::text, 'to_unit_id', $3::text))`, id, effect.String(), cause.String()); n != 1 {
			t.Errorf("%s: archive row without the batch's causal edge", id)
		}
	}
	if n := r.count(`SELECT count(*) FROM `+fq.StoreTableExplicit("memory_units", webhookTenant)+` WHERE id = $1`, obs); n != 0 {
		t.Error("derived observation kept")
	}
	if n := r.count(`SELECT count(*) FROM `+fq.TableExplicit("async_operations", webhookTenant)+` WHERE bank_id = $1 AND operation_type = 'graph_maintenance'`, bank); n != 1 {
		t.Errorf("%d graph maintenance operations", n)
	}
	for _, c := range []struct {
		ids    []string
		detail string
	}{
		{[]string{"nope"}, "Invalid memory_id: 'nope' is not a valid UUID"},
	} {
		if st, body := r.do("POST", url, map[string]any{"memory_ids": c.ids}); st != 400 || body["detail"] != c.detail {
			t.Errorf("%v: %d %v", c.ids, st, body)
		}
	}
}

// race runs hold in a transaction, then writer until it blocks on it, then then. A writer that
// already holds what then needs deadlocks.
func race(t *testing.T, p *pool.Pool, hold, then func(ctx context.Context, c *pool.Conn) error, writer func()) {
	t.Helper()
	ctx := fq.WithSchema(context.Background(), webhookTenant)
	holder, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if err := hold(ctx, holder); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	done := make(chan struct{})
	go func() { defer wg.Done(); defer close(done); writer() }()
	var pid int
	if err := holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	blocked := false
	for range 200 {
		select {
		case <-done:
			t.Fatal("the writer under test finished without waiting for the held row")
		default:
		}
		if _, err := holder.Exec(ctx, "SELECT pg_stat_clear_snapshot()"); err != nil {
			t.Fatal(err)
		}
		if err := holder.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))", pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !blocked {
		t.Fatal("the writer under test never blocked")
	}
	if err := then(ctx, holder); err != nil {
		t.Errorf("holder: %v", err)
	}
	if _, err := holder.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
}

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *logBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// Upstream test_retain_lock_order_deadlocks.py::test_removing_a_memory_does_not_deadlock_against_relink
// (81382cc6c). delete_one and delete_many have no route in this port.
func TestRemovingAMemoryDoesNotDeadlockAgainstRelink(t *testing.T) {
	for _, path := range []string{"invalidate", "bulk_invalidate", "delete_document", "delete_type"} {
		t.Run(path, func(t *testing.T) {
			r, bank := newCatchupRig(t)
			victim, gone := ids.NewUUID(), ids.NewUUID()
			doc := "doc-" + ids.NewHex()[:8]
			mu := fq.StoreTableExplicit("memory_units", webhookTenant)
			r.exec(`INSERT INTO `+fq.StoreTableExplicit("documents", webhookTenant)+` (id, bank_id, original_text, content_hash) VALUES ($1, $2, 'x', 'h')`, doc, bank)
			r.exec(`INSERT INTO `+mu+` (id, bank_id, text, fact_type, event_date) VALUES ($1, $2, 'f', 'experience', now())`, victim, bank)
			r.exec(`INSERT INTO `+mu+` (id, bank_id, text, fact_type, event_date, document_id) VALUES ($1, $2, 'f', 'experience', now(), $3)`, gone, bank, doc)
			r.exec(`INSERT INTO `+fq.StoreTableExplicit("memory_links", webhookTenant)+` (from_unit_id, to_unit_id, link_type, weight, bank_id) VALUES ($1, $2, 'semantic', 0.9, $3)`, victim, gone, bank)

			logs := &logBuffer{}
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			store := pg.New(r.engine().Names)
			var status int
			var resp map[string]any
			race(t, r.pool,
				func(ctx context.Context, c *pool.Conn) error {
					_, err := c.Exec(ctx, `SELECT id FROM `+mu+` WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`, []string{victim.String(), gone.String()})
					return err
				},
				func(ctx context.Context, c *pool.Conn) error {
					return links.InsertLinks(ctx, store, c.Conn, []links.Link{{From: victim.String(), To: gone.String(), Type: "semantic", Weight: 0.9}}, bank, links.InsertChunkSize)
				},
				func() {
					base := "/v1/default/banks/" + bank
					switch path {
					case "invalidate":
						status, resp = r.do("PATCH", base+"/memories/"+gone.String(), map[string]any{"state": "invalidated"})
					case "bulk_invalidate":
						status, resp = r.do("POST", base+"/memories/invalidate", map[string]any{"memory_ids": []string{gone.String()}})
					case "delete_document":
						status, resp = r.do("DELETE", base+"/documents/"+doc, nil)
					default:
						status, resp = r.do("DELETE", base+"/memories?type=experience", nil)
					}
				})
			if status != 200 {
				t.Errorf("removal: %d %v", status, resp)
			}
			if strings.Contains(logs.String(), "Deadlock detected") {
				t.Error("the removal deadlocked and was retried")
			}
			if n := r.count(`SELECT count(*) FROM `+mu+` WHERE id = $1`, gone); n != 0 {
				t.Error("memory still live")
			}
		})
	}
}

// Upstream test_bulk_document_delete.py::test_invalidate_takes_the_bank_row_before_its_memory,
// for the single and the bulk invalidate.
func TestInvalidateTakesTheBankRowFirst(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		r, bank := newCatchupRig(t)
		unit := r.bulkDocument(bank, "A")
		mu := fq.StoreTableExplicit("memory_units", webhookTenant)
		ctx := fq.WithSchema(context.Background(), webhookTenant)
		holder, err := r.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec(ctx, "BEGIN"); err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec(ctx, `SELECT bank_id FROM `+fq.TableExplicit("banks", webhookTenant)+` WHERE bank_id = $1 FOR NO KEY UPDATE`, bank); err != nil {
			t.Fatal(err)
		}
		done := make(chan int, 1)
		go func() {
			var st int
			if bulk {
				st, _ = r.do("POST", "/v1/default/banks/"+bank+"/memories/invalidate", map[string]any{"memory_ids": []string{unit.String()}})
			} else {
				st, _ = r.do("PATCH", "/v1/default/banks/"+bank+"/memories/"+unit.String(), map[string]any{"state": "invalidated"})
			}
			done <- st
		}()
		time.Sleep(time.Second)
		if n := r.count(`SELECT count(*) FROM `+mu+` WHERE id = $1`, unit); n != 1 {
			t.Errorf("bulk %v: the memory moved while the bank row was held", bulk)
		}
		if _, err := holder.Exec(ctx, "ROLLBACK"); err != nil {
			t.Fatal(err)
		}
		holder.Release()
		if st := <-done; st != 200 {
			t.Errorf("bulk %v: %d", bulk, st)
		}
		if n := r.count(`SELECT count(*) FROM `+mu+` WHERE id = $1`, unit); n != 0 {
			t.Errorf("bulk %v: memory not invalidated", bulk)
		}
	}
}

// Upstream test_bank_templates.py::test_default_template_applied_whatever_write_creates_the_bank
// (f0c89ac28). The page and mental-model cases need an embedder, which this rig lacks; they go
// through the same WriteInBank.
func TestDefaultTemplateWhateverWriteCreatesTheBank(t *testing.T) {
	r := newWebhookRig(t, webhookDB(t), `HINDSIGHT_API_DEFAULT_BANK_TEMPLATE={"version": "1", "bank": {"reflect_mission": "default-env-mission"}}`)
	for _, c := range []struct {
		name, path string
		body       map[string]any
	}{
		{"folder", "knowledge-base/folders", map[string]any{"name": "Initiatives"}},
		{"directive", "directives", map[string]any{"name": "Be brief", "content": "Answer briefly."}},
		{"webhook", "webhooks", map[string]any{"url": "https://example.com/hook", "event_types": []string{"consolidation.completed"}}},
		{"async-retain", "memories", map[string]any{"items": []map[string]any{{"content": "Alice works at Google"}}, "async": true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			bank := newBankID("tpl")
			if st, body := r.do("POST", "/v1/default/banks/"+bank+"/"+c.path, c.body); st != 200 && st != 201 {
				t.Fatalf("%d %v", st, body)
			}
			_, cfg := r.do("GET", "/v1/default/banks/"+bank+"/config", nil)
			if o, _ := cfg["overrides"].(map[string]any); o["reflect_mission"] != "default-env-mission" {
				t.Errorf("overrides %v", cfg["overrides"])
			}
		})
	}
}

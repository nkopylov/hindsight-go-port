//go:build integration

package worker

import (
	"context"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/fold"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
)

const retainWebhookSchema = "worker_retain_webhook_it"

type retainWebhookEnv struct {
	t          *testing.T
	e          *engine.Engine
	mock       *mock.LLM
	entry      *entry.Service
	bankID     string
	subBatches atomic.Int32
}

// openRetainWebhookEnv opens an engine with the mock LLM and one bank subscribed to retain.completed.
func openRetainWebhookEnv(t *testing.T, bankID string, env ...string) *retainWebhookEnv {
	t.Helper()
	ctx := context.Background()
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(srv.Close)
	environ := append([]string{
		"HINDSIGHT_API_DATABASE_SCHEMA=" + retainWebhookSchema,
		"HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=test",
		"HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false",
	}, env...)
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{retainWebhookSchema}, Configured: retainWebhookSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
	opts.MinSize, opts.MaxSize = 1, 10
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, apikey.None{Schema: retainWebhookSchema}, clock.Real{})
	t.Cleanup(e.Close)
	emb, err := embeddings.Open(ctx, &cfg.Static, environ)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.New(e, clock.Real{}, emb, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := &retainWebhookEnv{t: t, e: e, mock: mock.New("mock", "mock-model"), bankID: bankID}
	rt.LLM.Impl = w.mock
	if w.entry, err = rt.Entry(); err != nil {
		t.Fatal(err)
	}
	w.entry.Internal = func(ctx context.Context, r entry.InternalRequest) (pipeline.Result, error) {
		w.subBatches.Add(1)
		return rt.Run(ctx, r)
	}
	w.exec("DELETE FROM "+retainWebhookSchema+".banks WHERE bank_id = $1", bankID)
	w.exec("DELETE FROM "+retainWebhookSchema+".async_operations WHERE bank_id = $1", bankID)
	w.exec("DELETE FROM "+retainWebhookSchema+".webhooks WHERE bank_id = $1", bankID)
	w.exec("INSERT INTO "+retainWebhookSchema+".banks (bank_id) VALUES ($1)", bankID)
	w.exec("INSERT INTO "+retainWebhookSchema+`.webhooks (id, bank_id, url, secret, event_types, enabled, created_at, updated_at)
		VALUES (gen_random_uuid(), $1, 'https://example.com/retain-hook', NULL, '{retain.completed}', true, NOW(), NOW())`, bankID)
	return w
}

func (w *retainWebhookEnv) exec(sql string, args ...any) {
	w.t.Helper()
	c, err := w.e.Pool.Acquire(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *retainWebhookEnv) strings(sql string, args ...any) []string {
	w.t.Helper()
	c, err := w.e.Pool.Acquire(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(context.Background(), sql, args...)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *retainWebhookEnv) loads(s string) *pyjson.OrderedMap {
	w.t.Helper()
	v, err := pyjson.LoadsString(s)
	if err != nil {
		w.t.Fatal(err)
	}
	return v.(*pyjson.OrderedMap)
}

// events are the decoded event bodies of the bank's queued retain.completed deliveries.
func (w *retainWebhookEnv) events() []*pyjson.OrderedMap {
	w.t.Helper()
	var out []*pyjson.OrderedMap
	for _, s := range w.strings("SELECT task_payload->>'payload' FROM "+retainWebhookSchema+`.async_operations
		WHERE operation_type = 'webhook_delivery' AND bank_id = $1 AND task_payload->>'event_type' = 'retain.completed'
		ORDER BY created_at`, w.bankID) {
		out = append(out, w.loads(s))
	}
	return out
}

func (w *retainWebhookEnv) wantDeliveries(n int) []*pyjson.OrderedMap {
	w.t.Helper()
	ev := w.events()
	if len(ev) != n {
		w.t.Fatalf("%d retain.completed deliveries, want %d", len(ev), n)
	}
	return ev
}

func (w *retainWebhookEnv) retain(items []pipeline.Item, opID string, factory bool) {
	w.t.Helper()
	req := entry.Request{BankID: w.bankID, Items: items, RC: &engine.RequestContext{Internal: true}}
	if factory {
		req.OutboxFactory = w.entry.RetainOutboxFactory(w.bankID, opID)
	} else {
		req.Outbox = w.entry.RetainOutbox(w.bankID, items, opID)
	}
	if _, err := w.entry.RetainBatchAsync(fq.WithSchema(context.Background(), retainWebhookSchema), req); err != nil {
		w.t.Fatal(err)
	}
}

func (w *retainWebhookEnv) extractNothing() {
	w.mock.SetResponseCallback(func([]llm.Message, string) any {
		m := pyjson.NewOrderedMap()
		m.Set("facts", []any{})
		return m
	})
}

func (w *retainWebhookEnv) units(documentID string) string {
	w.t.Helper()
	return w.strings("SELECT count(*)::text FROM "+retainWebhookSchema+".memory_units WHERE bank_id = $1 AND document_id = $2", w.bankID, documentID)[0]
}

// runQueued runs every pending retain of the bank, as the worker would, and returns how many ran.
func (w *retainWebhookEnv) runQueued() int {
	w.t.Helper()
	x := &Executor{Engine: w.e, Banks: banks.New(w.e), Retain: w.entry}
	queued := w.strings("SELECT task_payload::text FROM "+retainWebhookSchema+`.async_operations
		WHERE bank_id = $1 AND operation_type = 'retain' AND status = 'pending' ORDER BY created_at`, w.bankID)
	for _, q := range queued {
		p := w.loads(q)
		op, _ := p.Get("operation_id")
		if err := x.Execute(context.Background(), &Task{OperationID: op.(string), OperationType: "retain", BankID: w.bankID,
			Schema: retainWebhookSchema, Payload: p}); err != nil {
			w.t.Fatal(err)
		}
	}
	return len(queued)
}

func docItem(content, documentID string) pipeline.Item {
	m := pyjson.NewOrderedMap()
	m.Set("content", content)
	m.Set("document_id", documentID)
	return m
}

func eventData(ev *pyjson.OrderedMap, key string) string {
	d, _ := ev.Get("data")
	v, ok := d.(*pyjson.OrderedMap).Get(key)
	if !ok {
		return "<absent>"
	}
	return fmt.Sprint(v)
}

func TestRetainCompletedWebhookUpstream(t *testing.T) {
	t.Run("test_fire_retain_webhook_queues_per_document", func(t *testing.T) {
		w := openRetainWebhookEnv(t, "wh-retain")
		cb := w.entry.RetainOutbox(w.bankID, []pipeline.Item{
			docItem("Alice works at Google", "doc-1"), docItem("Bob loves Python", "doc-2")}, "test-op-123")
		c, err := w.e.Pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		err = cb(fq.WithSchema(context.Background(), retainWebhookSchema), c.Conn)
		c.Release()
		if err != nil {
			t.Fatal(err)
		}
		docs := map[string]bool{}
		for _, ev := range w.wantDeliveries(2) {
			docs[eventData(ev, "document_id")] = true
		}
		if !docs["doc-1"] || !docs["doc-2"] {
			t.Fatalf("documents %v", docs)
		}
	})

	t.Run("test_async_batch_retain_queues_one_webhook_per_document", func(t *testing.T) {
		ctx := context.Background()
		w := openRetainWebhookEnv(t, "wh-retain-batch")
		if _, err := w.entry.SubmitAsyncRetain(ctx, entry.AsyncRequest{BankID: w.bankID, RC: &engine.RequestContext{Internal: true},
			Items: []pipeline.Item{docItem("Alice works at Google", "doc-1"), docItem("Bob loves Python", "doc-2")}}); err != nil {
			t.Fatal(err)
		}
		if n := w.runQueued(); n != 1 {
			t.Fatalf("%d queued retains, want 1", n)
		}
		docs, ops := map[string]int{}, map[string]bool{}
		for _, ev := range w.wantDeliveries(2) {
			docs[eventData(ev, "document_id")]++
			id, _ := ev.Get("operation_id")
			ops[fmt.Sprint(id)] = true
		}
		if docs["doc-1"] != 1 || docs["doc-2"] != 1 {
			t.Errorf("deliveries per document %v", docs)
		}
		if len(ops) != 1 || ops[""] {
			t.Errorf("event operation ids %v, want one", ops)
		}
	})

	// The event names the operation the caller was given, not the child that ran it, whether
	// the batch was split or not (upstream f459ff68d, #7447).
	for _, children := range []int{1, 2} {
		t.Run(fmt.Sprintf("test_async_retain_webhook_reports_the_returned_operation_id/%d", children), func(t *testing.T) {
			ctx := context.Background()
			var env []string
			if children > 1 {
				env = append(env, "HINDSIGHT_API_RETAIN_BATCH_TOKENS=1")
			}
			w := openRetainWebhookEnv(t, "wh-op-id", env...)
			submitted, err := w.entry.SubmitAsyncRetain(ctx, entry.AsyncRequest{BankID: w.bankID, RC: &engine.RequestContext{Internal: true},
				Items: []pipeline.Item{docItem("Alice works at Google", "doc-1"), docItem("Bob works at Microsoft", "doc-2")}})
			if err != nil {
				t.Fatal(err)
			}
			if n := w.runQueued(); n != children {
				t.Fatalf("%d child operations, want %d", n, children)
			}
			got := map[string]string{}
			for _, ev := range w.wantDeliveries(2) {
				id, _ := ev.Get("operation_id")
				got[eventData(ev, "document_id")] = fmt.Sprint(id)
			}
			if want := map[string]string{"doc-1": submitted.OperationID, "doc-2": submitted.OperationID}; !maps.Equal(got, want) {
				t.Fatalf("event operation ids %v, want %v", got, want)
			}
		})
	}

	// Three queued appends that ran as one execution still send three callers' ids.
	t.Run("test_folded_retains_each_report_their_own_operation_id", func(t *testing.T) {
		ctx := context.Background()
		w := openRetainWebhookEnv(t, "wh-fold-op-id")
		var submitted []string
		for _, turn := range []string{"Alice works at Google.", "Bob works at Microsoft.", "Carol works at Amazon."} {
			it := docItem(turn, "chat")
			it.Set("update_mode", "append")
			r, err := w.entry.SubmitAsyncRetain(ctx, entry.AsyncRequest{BankID: w.bankID, RC: &engine.RequestContext{Internal: true}, Items: []pipeline.Item{it}})
			if err != nil {
				t.Fatal(err)
			}
			submitted = append(submitted, r.OperationID)
		}
		queued := w.strings("SELECT task_payload::text FROM "+retainWebhookSchema+`.async_operations
			WHERE bank_id = $1 AND operation_type = 'retain' AND status = 'pending' ORDER BY created_at`, w.bankID)
		if len(queued) != 3 {
			t.Fatalf("%d queued retains, want 3", len(queued))
		}
		primary := w.loads(queued[0])
		var contents, refs []any
		var folded []string
		for i, q := range queued {
			p := w.loads(q)
			c, _ := p.Get("contents")
			contents = append(contents, c.([]any)...)
			op, _ := p.Get("operation_id")
			refs = append(refs, fold.MemberRef{OperationID: op.(string), ItemsCount: 1}.ToPayload())
			if i > 0 {
				folded = append(folded, op.(string))
			}
		}
		primary.Set("contents", contents)
		primary.Set("_fold_members", refs)
		op, _ := primary.Get("operation_id")
		x := &Executor{Engine: w.e, Banks: banks.New(w.e), Retain: w.entry}
		if err := x.Execute(ctx, &Task{OperationID: op.(string), OperationType: "retain", BankID: w.bankID, Schema: retainWebhookSchema,
			Payload: primary, Folded: folded}); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, ev := range w.wantDeliveries(3) {
			if d := eventData(ev, "document_id"); d != "chat" {
				t.Errorf("document %s", d)
			}
			id, _ := ev.Get("operation_id")
			got = append(got, fmt.Sprint(id))
		}
		slices.Sort(got)
		slices.Sort(submitted)
		if !slices.Equal(got, submitted) {
			t.Fatalf("event operation ids %v, want %v", got, submitted)
		}
	})

	t.Run("test_retain_fires_outbox_on_chunk_batch_boundary", func(t *testing.T) {
		w := openRetainWebhookEnv(t, "wh-boundary", "HINDSIGHT_API_RETAIN_CHUNK_BATCH_SIZE=1")
		w.retain([]pipeline.Item{docItem("Alice works at Google", "doc-boundary")}, "op-boundary", false)
		w.wantDeliveries(1)
	})

	t.Run("a changed document sends one event over several delta batches", func(t *testing.T) {
		w := openRetainWebhookEnv(t, "wh-delta", "HINDSIGHT_API_RETAIN_CHUNK_BATCH_SIZE=1", "HINDSIGHT_API_RETAIN_CHUNK_SIZE=200")
		kept := strings.Repeat("Alice works at Google. ", 8)
		body := func(name string) string {
			return kept + "\n\n" + strings.Repeat(name+" works at Amazon. ", 8) + "\n\n" + strings.Repeat(name+" lives in Paris. ", 8)
		}
		w.retain([]pipeline.Item{docItem(body("Bob"), "doc-delta")}, "op-delta-1", false)
		w.wantDeliveries(1)
		w.retain([]pipeline.Item{docItem(body("Eve"), "doc-delta")}, "op-delta-2", false)
		w.wantDeliveries(2)
	})

	t.Run("test_retain_fires_outbox_once_across_packed_sub_batches", func(t *testing.T) {
		w := openRetainWebhookEnv(t, "wh-packed", "HINDSIGHT_API_RETAIN_BATCH_TOKENS=12")
		var items []pipeline.Item
		for i := range 4 {
			items = append(items, docItem(fmt.Sprintf("Person %d works at Company %d in City %d.", i, i, i), fmt.Sprintf("doc-packed-%d", i)))
		}
		w.retain(items, "op-packed", false)
		if n := w.subBatches.Load(); n < 2 {
			t.Fatalf("the batch never split (%d sub-batches)", n)
		}
		w.wantDeliveries(len(items))
	})

	t.Run("test_retain_fires_outbox_once_across_sliced_sub_batches", func(t *testing.T) {
		w := openRetainWebhookEnv(t, "wh-sliced", "HINDSIGHT_API_RETAIN_BATCH_TOKENS=12")
		facts := make([]string, 300)
		for i := range facts {
			facts[i] = fmt.Sprintf("Fact number %d concerns Team %d in Region %d.", i, i, i)
		}
		w.retain([]pipeline.Item{docItem(strings.Join(facts, " "), "doc-sliced")}, "op-sliced", false)
		if n := w.subBatches.Load(); n < 2 {
			t.Fatalf("the document was never sliced (%d sub-batches)", n)
		}
		w.wantDeliveries(1)
	})

	t.Run("test_retain_fires_outbox_when_final_batch_extracts_zero_facts", func(t *testing.T) {
		w := openRetainWebhookEnv(t, "wh-zerofact")
		w.extractNothing()
		w.retain([]pipeline.Item{docItem("nothing extractable here", "doc-zero")}, "op-zero", false)
		w.wantDeliveries(1)
	})

	for _, factory := range []bool{false, true} {
		t.Run(fmt.Sprintf("test_retain_completed_payload_carries_memory_unit_count/factory_%t", factory), func(t *testing.T) {
			w := openRetainWebhookEnv(t, "wh-count")
			items := []pipeline.Item{docItem("Alice works at Google", "doc-counted")}
			if factory {
				items = append(items, docItem("Bob works at Microsoft", "doc-counted-other"))
			}
			w.retain(items, "op-counted", factory)
			docs := map[string]bool{}
			for _, ev := range w.wantDeliveries(len(items)) {
				doc := eventData(ev, "document_id")
				docs[doc] = true
				stored := w.units(doc)
				if stored == "0" {
					t.Fatalf("%s: the mock LLM extracted no facts", doc)
				}
				if got := eventData(ev, "memory_unit_count"); got != stored {
					t.Errorf("%s: memory_unit_count %s, stored %s", doc, got, stored)
				}
			}
			if len(docs) != len(items) {
				t.Errorf("documents %v", docs)
			}
		})
	}

	t.Run("test_retain_completed_payload_reports_zero_for_zero_fact_document", func(t *testing.T) {
		w := openRetainWebhookEnv(t, "wh-zerocount")
		w.extractNothing()
		w.retain([]pipeline.Item{docItem("nothing extractable here", "doc-zero-count")}, "op-zero-count", false)
		if got := eventData(w.wantDeliveries(1)[0], "memory_unit_count"); got != "0" {
			t.Errorf("memory_unit_count %s, want 0", got)
		}
	})

	t.Run("test_retain_completed_payload_counts_document_not_units_created", func(t *testing.T) {
		w := openRetainWebhookEnv(t, "wh-delta-count")
		for _, op := range []string{"op-first", "op-second"} {
			w.retain([]pipeline.Item{docItem("Alice works at Google", "doc-unchanged")}, op, false)
		}
		for _, ev := range w.wantDeliveries(2) {
			if got := eventData(ev, "memory_unit_count"); got == "0" || got == "<absent>" {
				t.Errorf("unchanged re-retain reported a zero-fact document: %s", got)
			}
		}
	})
}

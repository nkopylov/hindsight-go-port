//go:build integration

package operations_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const B = "/v1/default/banks/"

// opIDs are the operation ids of the Python run, the same on both sides once copied.
type opIDs struct {
	batch1, batch2, batch3, consolidation string
	b1children, b2children, b3children    []string
}

func readOpIDs(t *testing.T, ctx context.Context, p *pairEnv) opIDs {
	t.Helper()
	rows, err := p.connect(t, ctx, p.dbA).Query(ctx, `
		SELECT operation_id::text, operation_type, COALESCE(result_metadata->>'parent_operation_id', '')
		FROM public.async_operations WHERE bank_id = 'ops'
		ORDER BY created_at, (result_metadata->>'sub_batch_index')::int NULLS FIRST`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids opIDs
	var parents []string
	children := map[string][]string{}
	for rows.Next() {
		var id, typ, parent string
		if err := rows.Scan(&id, &typ, &parent); err != nil {
			t.Fatal(err)
		}
		switch {
		case typ == "batch_retain":
			parents = append(parents, id)
		case typ == "consolidation":
			ids.consolidation = id
		case parent != "":
			children[parent] = append(children[parent], id)
		}
	}
	if len(parents) != 3 || ids.consolidation == "" {
		t.Fatalf("python run left %d batch parents, consolidation %q", len(parents), ids.consolidation)
	}
	ids.batch1, ids.batch2, ids.batch3 = parents[0], parents[1], parents[2]
	ids.b1children, ids.b2children, ids.b3children = children[ids.batch1], children[ids.batch2], children[ids.batch3]
	if len(ids.b1children) != 3 || len(ids.b2children) != 1 || len(ids.b3children) != 1 {
		t.Fatalf("children per batch: %d, %d, %d", len(ids.b1children), len(ids.b2children), len(ids.b3children))
	}
	return ids
}

func bigItem(word string) string {
	return `{"content": "` + strings.Repeat(word+" ", 11000) + `"}`
}

// goEngine is an engine over side B's database, for calling Go functions that have no route yet.
func goEngine(t *testing.T, ctx context.Context, p *pairEnv) *engine.Engine {
	t.Helper()
	pl, err := pool.Open(ctx, pool.Options{URL: p.dbB, MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clock.Real{})
	t.Cleanup(e.Close)
	return e
}

// TestScenarioVsPython runs the operation endpoints on async_operations rows a Python run wrote:
// three batch retains (one split into three sub-batches) and a consolidation, submitted to the
// Python server and copied to the Go side, then moved through worker-like states by SQL. Every
// answer and the database after every step are compared.
func TestScenarioVsPython(t *testing.T) {
	p := newPairEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	step := 0
	next := func() { step++; p.advance(t, step) }

	next()
	p.replay(t, ctx, "banks",
		te("ops", "PUT", B+"ops", `{}`),
		te("other", "PUT", B+"ops-other", `{}`),
		te("alias", "POST", B+"ops/aliases", `{"alias":"ops-alias"}`))

	retain := func(body string) {
		next()
		if code, b := p.send(t, ctx, p.a.BaseURL, "POST", B+"ops/memories", body); code != 200 {
			t.Fatalf("python retain: %d %s", code, b)
		}
	}
	retain(`{"async": true, "items": [` + bigItem("alpha") + `,` + bigItem("beta") + `,` + bigItem("gamma") + `]}`)
	retain(`{"async": true, "items": [{"content": "Alice adopted a greyhound.", "document_id": "doc-single"}]}`)
	retain(`{"async": true, "items": [{"content": "Bob fires pottery.", "document_id": "doc-heal"}, {"content": "Kiln at 1200C.", "document_id": "doc-heal-2"}]}`)
	next()
	if code, b := p.send(t, ctx, p.a.BaseURL, "POST", B+"ops/consolidate", `{}`); code != 200 {
		t.Fatalf("python consolidate: %d %s", code, b)
	}
	p.copyOperations(t, ctx, "ops")
	p.check(t, ctx, "python-run")
	ids := readOpIDs(t, ctx, p)
	c1, c2, c3 := ids.b1children[0], ids.b1children[1], ids.b1children[2]

	next()
	p.exec(t, ctx, `
		UPDATE public.async_operations SET status = 'completed', worker_id = 'w1', claimed_at = now(), completed_at = now(),
			result_metadata = result_metadata || '{"unit_ids_count": 4, "extraction_errors_count": 1, "extraction_errors_sample": ["bad date"]}'
			WHERE operation_id = $1`, c1)
	p.exec(t, ctx, `UPDATE public.async_operations SET status = 'failed', worker_id = 'w1', claimed_at = now(),
			error_message = E'RuntimeError: provider down\n\nTraceback:\n  File "x"' WHERE operation_id = $1`, c2)
	p.exec(t, ctx, `UPDATE public.async_operations SET status = 'processing', worker_id = 'w2', claimed_at = now(),
			result_metadata = result_metadata || '{"progress": {"stage": "extracting", "at": "2026-03-01T09:05:00+00:00", "processed": 1, "total": 3, "detail": {"facts": 2}}}'
			WHERE operation_id = $1`, c3)
	p.exec(t, ctx, `UPDATE public.async_operations SET status = 'failed', error_message = 'TimeoutError' WHERE operation_id = $1`, ids.b2children[0])
	p.exec(t, ctx, `UPDATE public.async_operations SET status = 'completed', completed_at = now(),
			result_metadata = result_metadata || '{"unit_ids_count": 1}' WHERE operation_id = $1`, ids.b3children[0])
	p.exec(t, ctx, `UPDATE public.async_operations SET status = 'completed', completed_at = now(), worker_id = 'w3', claimed_at = now(),
			result_metadata = '{"progress": {"stage": "done", "at": "2026-03-01T09:06:00+00:00", "processed": 2, "total": 2}}' WHERE operation_id = $1`, ids.consolidation)
	p.exec(t, ctx, `INSERT INTO public.async_operations (operation_id, bank_id, operation_type, status, result_metadata, task_payload, error_message, retry_count, next_retry_at, completed_at) VALUES
		('00000000-0000-4000-8000-0000000000a1', 'ops', 'retain', 'failed', '{"items_count": 2}', NULL, 'restored', 2, NULL, NULL),
		('00000000-0000-4000-8000-0000000000a2', 'ops', 'refresh_mental_model', 'pending', '{"mental_model_id": "mm-1", "name": "Pets"}',
			'{"type": "refresh_mental_model", "mental_model_id": "mm-1"}', NULL, 1, now() + interval '1 hour', NULL),
		('00000000-0000-4000-8000-0000000000a3', 'ops', 'refresh_mental_model', 'completed',
			'{"mental_model_id": "mm-2", "outcome": "refresh_failed_delta_not_applied", "failure_reason": "delta_ops_failed", "content_len": 3}',
			'{"type": "refresh_mental_model", "mental_model_id": "mm-2"}', NULL, 0, NULL, now()),
		('00000000-0000-4000-8000-0000000000a4', 'ops', 'refresh_mental_model', 'failed',
			'{"mental_model_id": "mm-3", "outcome": "bogus_future_value"}', '{"type": "refresh_mental_model"}', 'boom', 0, NULL, NULL),
		('00000000-0000-4000-8000-0000000000a5', 'ops', 'file_convert_retain', 'cancelled',
			'{"original_filename": "notes.pdf", "items_count": 1}', '{"type": "file_convert_retain"}', NULL, 0, NULL, NULL),
		('00000000-0000-4000-8000-0000000000b1', 'ops-other', 'consolidation', 'failed', '{}', '{"type": "consolidation"}', 'x', 0, NULL, NULL)`)
	p.check(t, ctx, "worker-states")

	const restored, deferred, refreshDone, refreshBogus, fileConvert, otherBank = "00000000-0000-4000-8000-0000000000a1",
		"00000000-0000-4000-8000-0000000000a2", "00000000-0000-4000-8000-0000000000a3", "00000000-0000-4000-8000-0000000000a4",
		"00000000-0000-4000-8000-0000000000a5", "00000000-0000-4000-8000-0000000000b1"
	opPath := func(bank, id string) string { return B + bank + "/operations/" + id }

	next()
	p.replay(t, ctx, "list",
		te("default", "GET", B+"ops/operations", ``),
		te("failed", "GET", B+"ops/operations?status=failed", ``),
		te("retain", "GET", B+"ops/operations?type=retain", ``),
		te("both", "GET", B+"ops/operations?type=retain&status=completed", ``),
		te("empty-filters", "GET", B+"ops/operations?status=&type=", ``),
		te("no-parents", "GET", B+"ops/operations?exclude_parents=true", ``),
		te("page", "GET", B+"ops/operations?limit=2&offset=3", ``),
		te("offset-past", "GET", B+"ops/operations?offset=500", ``),
		te("trimmed", "GET", B+"ops/operations?limit=5000", ``),
		te("limit-0", "GET", B+"ops/operations?limit=0", ``),
		te("offset-negative", "GET", B+"ops/operations?offset=-1", ``),
		te("offset-huge", "GET", B+"ops/operations?offset=99999999999999999999", ``),
		te("alias", "GET", B+"ops-alias/operations?status=pending", ``),
		te("missing-bank", "GET", B+"ops-none/operations", ``),
		te("other-bank", "GET", B+"ops-other/operations", ``),
		te("unknown-param", "GET", B+"ops/operations?zzz=1", ``))
	p.check(t, ctx, "list")

	next()
	p.replay(t, ctx, "get",
		te("parent", "GET", opPath("ops", ids.batch1), ``),
		te("parent-payload", "GET", opPath("ops", ids.batch1)+"?include_payload=true", ``),
		te("child-processing", "GET", opPath("ops", c3), ``),
		te("child-payload", "GET", opPath("ops", c1)+"?include_payload=true", ``),
		te("consolidation", "GET", opPath("ops", ids.consolidation)+"?include_payload=1", ``),
		te("restored", "GET", opPath("ops", restored)+"?include_payload=true", ``),
		te("deferred", "GET", opPath("ops", deferred), ``),
		te("refresh-done", "GET", opPath("ops", refreshDone), ``),
		te("refresh-bogus", "GET", opPath("ops", refreshBogus), ``),
		te("file-convert", "GET", opPath("ops", fileConvert), ``),
		te("not-found", "GET", opPath("ops", "11111111-2222-4333-8444-555555555555"), ``),
		te("other-bank", "GET", opPath("ops", otherBank), ``),
		te("missing-bank", "GET", opPath("ops-none", ids.batch1), ``),
		te("alias", "GET", opPath("ops-alias", ids.consolidation), ``),
		te("braces", "GET", opPath("ops", "{"+strings.ToUpper(c1)+"}"), ``),
		te("urn", "GET", opPath("ops", "urn:uuid:"+strings.ReplaceAll(c2, "-", "")), ``),
		te("invalid", "GET", opPath("ops", "not-a-uuid"), ``),
		te("invalid-short", "GET", opPath("ops", "1234"), ``),
		te("bad-bool", "GET", opPath("ops", c1)+"?include_payload=maybe", ``))
	p.check(t, ctx, "get")

	next()
	p.replay(t, ctx, "self-heal",
		te("pending-parent-failed-child", "GET", opPath("ops", ids.batch2), ``),
		te("uppercase-parent-no-children", "GET", opPath("ops", strings.ToUpper(ids.batch3)), ``),
		te("after", "GET", opPath("ops", ids.batch3), ``))
	p.check(t, ctx, "self-heal")

	next()
	parentAfter := te("parent-after", "GET", opPath("ops", ids.batch1), ``)
	parentAfter.ignore = []string{"completed_at"} // Hindsight leaves it empty (P2-FC-8)
	p.replay(t, ctx, "cancel",
		te("processing-child", "DELETE", opPath("ops", c3), ``),
		parentAfter,
		te("completed", "DELETE", opPath("ops", c1), ``),
		te("again", "DELETE", opPath("ops", c3), ``),
		te("deferred", "DELETE", opPath("ops", deferred), ``),
		te("missing", "DELETE", opPath("ops", "11111111-2222-4333-8444-555555555555"), ``),
		te("other-bank", "DELETE", opPath("ops", otherBank), ``),
		te("invalid", "DELETE", opPath("ops", "nope"), ``),
		te("alias", "DELETE", opPath("ops-alias", fileConvert), ``))
	p.exec(t, ctx, `UPDATE public.async_operations SET completed_at = updated_at WHERE operation_id = $1`, ids.batch1)
	p.check(t, ctx, "cancel")

	next()
	p.replay(t, ctx, "retry",
		te("failed-child", "POST", opPath("ops", c2)+"/retry", ``),
		te("batch-parent", "POST", opPath("ops", ids.batch1)+"/retry", ``),
		te("parent-after", "GET", opPath("ops", ids.batch1), ``),
		te("parent-again", "POST", opPath("ops", ids.batch1)+"/retry", ``),
		te("completed-parent", "POST", opPath("ops", ids.batch3)+"/retry", ``),
		te("completed", "POST", opPath("ops", ids.consolidation)+"/retry", ``),
		te("restored", "POST", opPath("ops", restored)+"/retry", ``),
		te("cancelled-deferred", "POST", opPath("ops", deferred)+"/retry", ``),
		te("file-convert", "POST", opPath("ops", fileConvert)+"/retry", ``),
		te("missing", "POST", opPath("ops", "11111111-2222-4333-8444-555555555555")+"/retry", ``),
		te("invalid", "POST", opPath("ops", "zz")+"/retry", ``),
		te("body-ignored", "POST", opPath("ops", c1)+"/retry", `{"x":1}`))
	p.check(t, ctx, "retry")

	next()
	p.exec(t, ctx, `UPDATE public.async_operations SET status = 'pending', next_retry_at = now() + interval '10 minutes' WHERE operation_id = $1`, restored)
	p.exec(t, ctx, `UPDATE public.async_operations SET status = 'failed', error_message = 'again' WHERE operation_id = $1`, ids.b2children[0])
	hermes := hermesEntries(t, ids, restored)
	p.replay(t, ctx, "hermes", hermes...)
	p.check(t, ctx, "hermes")

	next()
	p.replay(t, ctx, "delete",
		te("pending", "DELETE", opPath("ops", c2)+"/delete", ``),
		te("completed", "DELETE", opPath("ops", ids.consolidation)+"/delete", ``),
		te("again", "DELETE", opPath("ops", ids.consolidation)+"/delete", ``),
		te("completed-child", "DELETE", opPath("ops", c1)+"/delete", ``),
		te("parent-after-child-delete", "GET", opPath("ops", ids.batch1), ``),
		te("cancelled", "DELETE", opPath("ops", deferred)+"/delete", ``),
		te("other-bank", "DELETE", opPath("ops", otherBank)+"/delete", ``),
		te("invalid", "DELETE", opPath("ops", "x")+"/delete", ``),
		te("list-after", "GET", B+"ops/operations?limit=100", ``))
	p.check(t, ctx, "delete")

	t.Run("submit", func(t *testing.T) { submitVsPython(t, ctx, p, next) })

	next()
	p.replay(t, ctx, "cleanup",
		te("ops", "DELETE", B+"ops", ``),
		te("other", "DELETE", B+"ops-other", ``),
		te("gone", "GET", B+"ops/operations", ``))
	p.check(t, ctx, "cleanup")
}

// hermesEntries are the Hermes 1.2.4 status probe and retry, with the headers its SDK sends.
func hermesEntries(t *testing.T, ids opIDs, restored string) []*testEntry {
	t.Helper()
	tpls, err := scenario.LoadTemplates(filepath.Join(dbtest.RepoRoot(), "corpus", "sdk-bodies"))
	if err != nil {
		t.Fatal(err)
	}
	var out []*testEntry
	for _, c := range []struct{ call, id, op string }{
		{"operation-status", "status-parent", ids.batch1},
		{"operation-status", "status-healed", ids.batch2},
		{"operation-status", "status-missing", "11111111-2222-4333-8444-555555555555"},
		{"retry-operation", "retry-deferred-restored", restored},
		{"retry-operation", "retry-failed-child", ids.b2children[0]},
		{"operation-status", "status-retried-child", ids.b2children[0]},
		{"retry-operation", "retry-healed-parent", ids.batch2},
	} {
		tpl := tpls[c.call]
		if tpl == nil {
			t.Fatalf("no capture %s", c.call)
		}
		headers := map[string]string{}
		for _, h := range scenario.SentHeaders {
			if v, ok := tpl.Headers[h]; ok {
				headers[h] = v
			}
		}
		path := strings.NewReplacer(scenario.Marker("bank"), "ops", scenario.Marker("operation_id"), c.op).Replace(tpl.Path)
		out = append(out, &testEntry{id: c.id, method: tpl.Method, path: path, headers: headers})
	}
	return out
}

// submitVsPython enqueues consolidations through the Python route on side A and through
// submit.Submit with the same arguments on side B, and compares the rows.
func submitVsPython(t *testing.T, ctx context.Context, p *pairEnv, next func()) {
	e := goEngine(t, ctx, p)
	callerRequested := func() *pyjson.OrderedMap {
		m := pyjson.NewOrderedMap()
		m.Set("caller_requested", true)
		return m
	}
	both := func(body string, req submit.Request) {
		t.Helper()
		next()
		code, b := p.send(t, ctx, p.a.BaseURL, "POST", B+req.BankID+"/consolidate", body)
		res, err := submit.Submit(ctx, e, req)
		switch {
		case code == 404:
			if err == nil || err.Error() != (&engine.ErrValidation{Status: 404, Reason: "Bank '" + req.BankID + "' not found"}).Error() {
				t.Fatalf("python 404 %s, go %v", b, err)
			}
		case code != 200 || err != nil:
			t.Fatalf("python %d %s, go %v", code, b, err)
		default:
			py := string(b)
			if strings.Contains(py, `"deduplicated":true`) != res.Deduplicated {
				t.Fatalf("python %s, go %+v", py, res)
			}
		}
	}
	unscoped := submit.Request{BankID: "ops", OperationType: "consolidation", TaskType: "consolidation", TaskPayload: callerRequested(), DedupeByBank: true}
	both(`{}`, unscoped)
	both(`{}`, unscoped)
	scopes := pyjson.NewOrderedMap()
	scopes.Set("observation_scopes", []any{[]any{"user:a"}, []any{"user:b", "x"}})
	scopes.Set("caller_requested", true)
	scoped := submit.Request{BankID: "ops", OperationType: "consolidation", TaskType: "consolidation", TaskPayload: scopes}
	both(`{"observation_scopes": [["user:a"], ["user:b", "x"]]}`, scoped)
	both(`{"observation_scopes": [["user:a"], ["user:b", "x"]]}`, scoped)
	missing := unscoped
	missing.BankID = "ops-none"
	both(`{}`, missing)
	p.check(t, ctx, "submit")
	p.replay(t, ctx, "submit-list", te("list", "GET", B+"ops/operations?type=consolidation", ``))
}

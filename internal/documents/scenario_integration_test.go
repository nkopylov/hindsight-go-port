//go:build integration

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

// pairEnv is the test's view of hsrun pair over the phase-1 seed: Python on side A, Go on side B.
type pairEnv struct {
	a, b       *httpdiff.Side
	dbA, dbB   string
	clockFile  string
	t0         time.Time
	dumpCfg    *dump.Config
	suite      *invariants.Suite
	step       int
	conns      map[string]*pgx.Conn
	httpClient *http.Client
}

func newPairEnv(t *testing.T) *pairEnv {
	t.Helper()
	for _, k := range []string{"HSRUN_A_URL", "HSRUN_B_URL", "HSRUN_A_DATABASE_URL", "HSRUN_B_DATABASE_URL", "HSRUN_T0", "HSRUN_CLOCK_FILE"} {
		if os.Getenv(k) == "" {
			t.Skipf("%s unset: run under hsrun pair --seed testdata/seed/p1.dump", k)
		}
	}
	t0, err := clock.Parse(os.Getenv("HSRUN_T0"))
	if err != nil {
		t.Fatal(err)
	}
	root := dbtest.RepoRoot()
	cfg, err := dump.LoadConfig(filepath.Join(root, "harness", "dump", "tables.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// The worker is off, so the queues the cascades fill are state to compare row by row.
	for _, q := range []string{"graph_maintenance_queue", "entity_maintenance_queue"} {
		cfg.Tables[q] = &dump.Table{Policy: dump.Exact}
	}
	suite, err := invariants.LoadSuite(filepath.Join(root, "harness", "sql"))
	if err != nil {
		t.Fatal(err)
	}
	return &pairEnv{
		a:         &httpdiff.Side{Name: "A", Kind: os.Getenv("HSRUN_A_KIND"), BaseURL: os.Getenv("HSRUN_A_URL")},
		b:         &httpdiff.Side{Name: "B", Kind: os.Getenv("HSRUN_B_KIND"), BaseURL: os.Getenv("HSRUN_B_URL")},
		dbA:       os.Getenv("HSRUN_A_DATABASE_URL"),
		dbB:       os.Getenv("HSRUN_B_DATABASE_URL"),
		clockFile: os.Getenv("HSRUN_CLOCK_FILE"),
		t0:        t0, dumpCfg: cfg, suite: suite,
		httpClient: httpdiff.NewClient(),
	}
}

func (p *pairEnv) next(t *testing.T) {
	t.Helper()
	p.step++
	if err := clock.WriteFile(p.clockFile, p.t0.Add(time.Duration(p.step)*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func (p *pairEnv) conn(t *testing.T, ctx context.Context, url string) *pgx.Conn {
	t.Helper()
	if c := p.conns[url]; c != nil {
		return c
	}
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if p.conns == nil {
		p.conns = map[string]*pgx.Conn{}
	}
	p.conns[url] = c
	return c
}

func (p *pairEnv) exec(t *testing.T, ctx context.Context, sql string) {
	t.Helper()
	for _, u := range []string{p.dbA, p.dbB} {
		if _, err := p.conn(t, ctx, u).Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
}

func entry(id, method, path, body string) *httpdiff.Entry {
	e := &httpdiff.Entry{ID: id, Method: method, Path: path, Source: "scenario:" + id}
	if body != "" {
		e.JSON = json.RawMessage(body)
	}
	return e
}

func (p *pairEnv) replay(t *testing.T, ctx context.Context, entries ...*httpdiff.Entry) {
	t.Helper()
	rep, err := httpdiff.Run(ctx, &httpdiff.Config{A: p.a, B: p.b, Entries: entries, T0: p.t0, Client: p.httpClient})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Differing > 0 {
		t.Fatalf("httpdiff: %d of %d responses differ\n%s", rep.Differing, rep.Requests, rep.Text())
	}
}

// check compares both databases after a step: equal hsdumps, the operations created since T0
// equal by type, status, payload, metadata and order, and the invariants on each side.
func (p *pairEnv) check(t *testing.T, ctx context.Context, step string) {
	t.Helper()
	da, err := dump.Dump(ctx, p.conn(t, ctx, p.dbA), dump.Options{Schema: "public", T0: p.t0, Config: p.dumpCfg})
	if err != nil {
		t.Fatal(err)
	}
	db, err := dump.Dump(ctx, p.conn(t, ctx, p.dbB), dump.Options{Schema: "public", T0: p.t0, Config: p.dumpCfg})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := dump.Diff(da, db, p.dumpCfg)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Empty() {
		t.Fatalf("%s: dumps differ\n%s", step, rep.String())
	}
	const ops = `SELECT jsonb_build_object('bank', bank_id, 'type', operation_type, 'status', status,
		'payload', task_payload - 'operation_id', 'metadata', result_metadata,
		'serialization_key', serialization_key, 'next_retry_at', next_retry_at)::text
		FROM public.async_operations WHERE created_at >= $1 ORDER BY created_at, operation_type`
	read := func(url string) []string {
		rows, err := p.conn(t, ctx, url).Query(ctx, ops, p.t0)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if a, b := read(p.dbA), read(p.dbB); !reflect.DeepEqual(a, b) {
		t.Fatalf("%s: operations differ\nA %s\nB %s", step, strings.Join(a, "\nA "), strings.Join(b, "\nB "))
	}
	for _, side := range []struct{ name, url string }{{"A", p.dbA}, {"B", p.dbB}} {
		r, err := invariants.Run(ctx, p.conn(t, ctx, side.url), p.suite, invariants.Options{Schemas: []string{"public"}, VectorIndexes: p.indexed(t, ctx)})
		if err != nil {
			t.Fatal(err)
		}
		if !r.OK {
			var b bytes.Buffer
			_ = r.WriteText(&b)
			t.Fatalf("%s: invariants on %s:\n%s", step, side.name, b.String())
		}
	}
}

// want fails unless the count query ($1 = T0) is positive on side A: the step reached the path
// it is meant to cover.
func (p *pairEnv) want(t *testing.T, ctx context.Context, what, sql string) {
	t.Helper()
	var n int
	if err := p.conn(t, ctx, p.dbA).QueryRow(ctx, sql, p.t0).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatalf("scenario did not reach its path: %s", what)
	}
}

func (p *pairEnv) indexed(t *testing.T, ctx context.Context) bool {
	t.Helper()
	var n int
	if err := p.conn(t, ctx, p.dbA).QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname LIKE 'idx\_mu\_emb\_%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

const docs = "/v1/default/banks/p1-docs/documents/"

func patch(id, doc, body string) *httpdiff.Entry { return entry(id, "PATCH", docs+doc, body) }
func get(id, doc string) *httpdiff.Entry         { return entry(id, "GET", docs+doc, "") }
func del(id, path string) *httpdiff.Entry        { return entry(id, "DELETE", path, "") }

func TestScenarioVsPython(t *testing.T) {
	p := newPairEnv(t)
	ctx := context.Background()
	t.Cleanup(func() {
		for _, c := range p.conns {
			_ = c.Close(context.Background())
		}
	})

	t.Run("patch-without-fields", func(t *testing.T) {
		p.next(t)
		p.replay(t, ctx,
			patch("patch-empty", "work-memo", `{}`),
			patch("patch-all-null", "work-memo", `{"tags":null,"add_tags":null,"remove_tags":null,"observation_scopes":null}`),
			patch("patch-unknown-only", "work-memo", `{"tagz":["x"]}`),
			patch("patch-tags-and-add", "work-memo", `{"tags":["a"],"add_tags":["b"]}`),
			patch("patch-tags-and-remove-empty", "work-memo", `{"tags":[],"remove_tags":[]}`),
			patch("patch-bad-scope", "work-memo", `{"observation_scopes":"bogus"}`),
			patch("patch-bad-tags-type", "work-memo", `{"tags":"work"}`),
			patch("patch-missing-doc", "nope", `{"tags":["x"]}`),
			patch("patch-missing-doc-partial", "nope", `{"add_tags":["x"]}`),
			patch("patch-missing-doc-scopes", "nope", `{"observation_scopes":"shared"}`),
			entry("patch-missing-bank", "PATCH", "/v1/default/banks/no-such-bank/documents/work-memo", `{"tags":["x"]}`),
		)
		p.check(t, ctx, "patch-without-fields")
	})

	t.Run("retag-add-remove", func(t *testing.T) {
		p.next(t)
		p.replay(t, ctx,
			patch("retag-add-remove", "work-memo", `{"add_tags":["q3","urgent","q3"],"remove_tags":["work","absent"]}`),
			get("get-after-add-remove", "work-memo"),
			entry("history-after-add-remove", "GET", docs+"work-memo/history", ""),
		)
		p.check(t, ctx, "retag-add-remove")
		p.want(t, ctx, "retag event on the pending consolidation",
			`SELECT count(*) FROM public.async_operations WHERE status = 'pending' AND operation_type = 'consolidation'
			AND result_metadata->'document_events' @> '[{"document_id": "work-memo", "kind": "retag"}]' AND $1::timestamptz IS NOT NULL`)
		p.next(t)
		p.replay(t, ctx,
			patch("retag-add-only-present", "work-memo", `{"add_tags":["q3"]}`),
			patch("retag-remove-only", "batch-a", `{"remove_tags":["family"]}`),
			patch("retag-empty-lists", "batch-b", `{"add_tags":[],"remove_tags":[]}`),
			get("get-batch-a", "batch-a"),
		)
		p.check(t, ctx, "retag-add-remove-2")
	})

	t.Run("replace-tags", func(t *testing.T) {
		p.next(t)
		p.exec(t, ctx, `UPDATE public.banks SET config = config || '{"entity_labels": [{"key": "Topic", "tag": true, "type": "text"}]}'::jsonb WHERE bank_id = 'p1-docs';
			UPDATE public.memory_units SET tags = tags || ARRAY['topic:baking']::varchar[]
			WHERE id = (SELECT id FROM public.memory_units WHERE bank_id = 'p1-docs' AND document_id = 'rezept-kuchen' ORDER BY text LIMIT 1);
			UPDATE public.memory_units SET tags = tags || ARRAY['mood:calm']::varchar[]
			WHERE id = (SELECT id FROM public.memory_units WHERE bank_id = 'p1-docs' AND document_id = 'rezept-kuchen' ORDER BY text DESC LIMIT 1)`)
		p.replay(t, ctx,
			patch("replace-reordered-noop", "session-log", `{"tags":["session:p1","session:p1"]}`),
			patch("replace-rezept", "rezept-kuchen", `{"tags":["dessert","source:chat"]}`),
			get("get-rezept", "rezept-kuchen"),
			patch("replace-clear-all", "batch-c", `{"tags":[]}`),
			patch("replace-session", "session-log", `{"tags":["session:p2","topic:x"]}`),
			entry("history-rezept", "GET", docs+"rezept-kuchen/history", ""),
		)
		p.check(t, ctx, "replace-tags")
		p.want(t, ctx, "label tags carried over the retag",
			`SELECT count(*) FROM public.memory_units WHERE document_id = 'rezept-kuchen' AND $1::timestamptz IS NOT NULL
			AND tags @> ARRAY['dessert', 'source:chat', 'topic:baking']::varchar[]
			AND EXISTS (SELECT 1 FROM public.memory_units WHERE document_id = 'rezept-kuchen' AND tags @> ARRAY['mood:calm']::varchar[])`)
	})

	t.Run("rescope", func(t *testing.T) {
		p.next(t)
		p.replay(t, ctx,
			patch("rescope-journal-shared", "journal%2F2026%2F02", `{"observation_scopes":"shared"}`),
			patch("rescope-batch-combined-noop", "batch-b", `{"observation_scopes":"combined"}`),
			patch("rescope-trip-explicit", "trip-notes", `{"observation_scopes":[["travel"],["family","travel"]]}`),
			get("get-trip", "trip-notes"),
		)
		p.check(t, ctx, "rescope")
		p.next(t)
		p.replay(t, ctx,
			patch("retag-renames-scope", "trip-notes", `{"tags":["family","voyage"]}`),
			patch("retag-two-changes-keep-scope", "trip-notes", `{"tags":["kin","voyage","extra"]}`),
			patch("rescope-glob", "notes_v2", `{"observation_scopes":[["topic:*"],["missing:*"]]}`),
			patch("rescope-and-retag", "work-memo", `{"tags":["work"],"observation_scopes":"per_tag"}`),
			patch("rescope-same-again", "work-memo", `{"observation_scopes":"per_tag"}`),
			patch("rescope-empty-list", "batch-a", `{"observation_scopes":[]}`),
			get("get-work-memo", "work-memo"),
		)
		p.check(t, ctx, "rescope-2")
		p.want(t, ctx, "a single-tag rename carried into the explicit scopes",
			`SELECT count(*) FROM public.memory_units WHERE bank_id = 'p1-docs' AND document_id = 'trip-notes'
			AND observation_scopes = '[["voyage"], ["family", "voyage"]]'::jsonb AND $1::timestamptz IS NOT NULL`)
	})

	t.Run("delete-document-with-observations", func(t *testing.T) {
		p.next(t)
		p.replay(t, ctx,
			del("delete-trip-pending-consolidation", docs+"trip-notes"),
			del("delete-trip-again", docs+"trip-notes"),
			get("get-trip-gone", "trip-notes"),
			entry("other-bank-trip-survives", "GET", "/v1/default/banks/p1-other/documents/trip-notes", ""),
		)
		p.check(t, ctx, "delete-trip")
		p.next(t)
		p.exec(t, ctx, `UPDATE public.async_operations SET status = 'cancelled'
			WHERE bank_id = 'p1-docs' AND status = 'pending' AND operation_type IN ('consolidation', 'graph_maintenance');
			UPDATE public.banks SET config = config || '{"enable_auto_consolidation": false}'::jsonb WHERE bank_id = 'p1-docs';
			UPDATE public.memory_units SET consolidated_at = now()
			WHERE bank_id = 'p1-docs' AND consolidated_at IS NULL AND fact_type IN ('world', 'experience')`)
		p.replay(t, ctx,
			del("delete-rezept-refreshes", docs+"rezept-kuchen"),
			del("delete-journal-slash", docs+"journal/2026/02"),
		)
		p.check(t, ctx, "delete-with-refreshes")
		p.want(t, ctx, "refresh queued for the cited kitchen facts",
			`SELECT count(*) FROM public.async_operations WHERE operation_type = 'refresh_mental_model' AND created_at >= $1`)
		p.next(t)
		p.exec(t, ctx, `UPDATE public.banks SET config = config - 'enable_auto_consolidation' WHERE bank_id = 'p1-docs'`)
		p.replay(t, ctx, del("delete-session-log", docs+"session-log"), del("delete-batch-b", docs+"batch-b"))
		p.check(t, ctx, "delete-session-log-batch-b")
		p.want(t, ctx, "consolidation queued after the delete",
			`SELECT count(*) FROM public.async_operations WHERE operation_type = 'consolidation' AND status = 'pending' AND created_at >= $1`)
	})

	t.Run("delete-nonexistent", func(t *testing.T) {
		p.next(t)
		p.replay(t, ctx,
			del("delete-missing-doc", docs+"never-was"),
			del("delete-missing-bank", "/v1/default/banks/no-such-bank/documents/x"),
			del("delete-empty-tail", docs+"%20"),
		)
		p.check(t, ctx, "delete-nonexistent")
	})

	t.Run("clear-typed", func(t *testing.T) {
		p.next(t)
		p.replay(t, ctx,
			del("clear-under-world", "/v1/default/banks/p1_under/memories?type=world"),
			del("clear-other-observation", "/v1/default/banks/p1-other/memories?type=observation"),
			del("clear-docs-experience", "/v1/default/banks/p1-docs/memories?type=experience"),
			del("clear-docs-unknown-type", "/v1/default/banks/p1-docs/memories?type=opinion"),
			del("clear-missing-bank-typed", "/v1/default/banks/no-such-bank/memories?type=world"),
		)
		p.check(t, ctx, "clear-typed")
		p.want(t, ctx, "consolidation queued after clearing world facts with observations",
			`SELECT count(*) FROM public.async_operations WHERE bank_id = 'p1_under' AND operation_type = 'consolidation' AND created_at >= $1`)
		p.next(t)
		p.exec(t, ctx, `INSERT INTO public.invalidated_memory_units (id, bank_id, text, fact_type, document_id, invalidated_at)
			SELECT '00000000-0000-4000-8000-0000000000a1', 'p1-docs', 'archived fact', 'world', 'work-memo', now()`)
		p.replay(t, ctx,
			del("clear-docs-world", "/v1/default/banks/p1-docs/memories?type=world"),
			del("clear-docs-observation", "/v1/default/banks/p1-docs/memories?type=observation"),
			del("clear-docs-empty-type", "/v1/default/banks/p1-docs/memories?type="),
			entry("docs-list-after-clears", "GET", "/v1/default/banks/p1-docs/documents", ""),
		)
		p.check(t, ctx, "clear-typed-2")
	})
}

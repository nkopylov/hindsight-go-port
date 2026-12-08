//go:build integration

package pg_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const bank = "p1-docs"

// cascadePair is the test's view of hsrun pair: side A's database for the Python primitives
// (through the cascade oracle), side B's for Go, both restored from the phase-1 seed.
type cascadePair struct {
	dbA, dbB  string
	t0        time.Time
	clockFile string
	cfg       *dump.Config
	py        *oracle.Pool
	e         *engine.Engine
	store     *pg.Store
	step      int
	conns     map[string]*pgx.Conn
}

func newCascadePair(t *testing.T, ctx context.Context) *cascadePair {
	t.Helper()
	for _, k := range []string{"HSRUN_A_DATABASE_URL", "HSRUN_B_DATABASE_URL", "HSRUN_T0", "HSRUN_CLOCK_FILE"} {
		if os.Getenv(k) == "" {
			t.Skipf("%s unset: run under hsrun pair --seed testdata/seed/p1.dump", k)
		}
	}
	root := dbtest.RepoRoot()
	t0, err := clock.Parse(os.Getenv("HSRUN_T0"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := dump.LoadConfig(filepath.Join(root, "harness", "dump", "tables.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// The queues are compared row by row here: the primitives under test fill them.
	for _, q := range []string{"graph_maintenance_queue", "entity_maintenance_queue"} {
		cfg.Tables[q] = &dump.Table{Policy: dump.Exact}
	}
	p := &cascadePair{dbA: os.Getenv("HSRUN_A_DATABASE_URL"), dbB: os.Getenv("HSRUN_B_DATABASE_URL"), t0: t0,
		clockFile: os.Getenv("HSRUN_CLOCK_FILE"), cfg: cfg}

	prof, err := proc.LoadProfile(filepath.Join(root, "harness", "profiles"), "p1-ref")
	if err != nil {
		t.Fatal(err)
	}
	env := func(db string) []string {
		out, err := prof.Expand(map[string]string{"HSRUN_PORT": "0", "HSRUN_DATABASE_URL": db,
			"HSRUN_PROXY_URL": "http://127.0.0.1:1", "HSRUN_FLASHRANK_CACHE": t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	p.py, err = oracle.Start(oracle.Options{Script: filepath.Join(root, "tools", "pyoracle", "cascade_server.py"),
		Env: env(p.dbA), Timeout: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.py.Close)

	conf, err := config.Load(env(p.dbB))
	if err != nil {
		t.Fatal(err)
	}
	pl, err := pool.Open(ctx, pool.Options{URL: p.dbB, MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	clk, err := clock.NewFile(p.clockFile)
	if err != nil {
		t.Fatal(err)
	}
	p.e = engine.New(conf, pl, apikey.None{Schema: "public"}, clk)
	t.Cleanup(p.e.Close)
	p.store = pg.New(p.e.Names)
	return p
}

func (p *cascadePair) next(t *testing.T) {
	t.Helper()
	p.step++
	if err := clock.WriteFile(p.clockFile, p.t0.Add(time.Duration(p.step)*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func (p *cascadePair) now(t *testing.T) time.Time {
	t.Helper()
	return p.e.Clock.Now()
}

func (p *cascadePair) conn(t *testing.T, ctx context.Context, url string) *pgx.Conn {
	t.Helper()
	if c := p.conns[url]; c != nil {
		return c
	}
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	if p.conns == nil {
		p.conns = map[string]*pgx.Conn{}
	}
	p.conns[url] = c
	return c
}

// exec runs sql on both databases.
func (p *cascadePair) exec(t *testing.T, ctx context.Context, sql string) {
	t.Helper()
	for _, u := range []string{p.dbA, p.dbB} {
		if _, err := p.conn(t, ctx, u).Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
}

// ids reads one id list from side A; both sides hold the same ids after the restore.
func (p *cascadePair) ids(t *testing.T, ctx context.Context, sql string) []string {
	t.Helper()
	rows, err := p.conn(t, ctx, p.dbA).Query(ctx, sql)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("no ids: %s", sql)
	}
	return out
}

func (p *cascadePair) newestOp(t *testing.T, ctx context.Context, url, opType string) string {
	t.Helper()
	var id string
	if err := p.conn(t, ctx, url).QueryRow(ctx, `SELECT operation_id::text FROM public.async_operations
		WHERE bank_id = $1 AND operation_type = $2 ORDER BY created_at DESC LIMIT 1`, bank, opType).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// check compares the hsdump of both databases and the operations created since T0, in order.
func (p *cascadePair) check(t *testing.T, ctx context.Context, step string) {
	t.Helper()
	da, err := dump.Dump(ctx, p.conn(t, ctx, p.dbA), dump.Options{Schema: "public", T0: p.t0, Config: p.cfg})
	if err != nil {
		t.Fatal(err)
	}
	db, err := dump.Dump(ctx, p.conn(t, ctx, p.dbB), dump.Options{Schema: "public", T0: p.t0, Config: p.cfg})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := dump.Diff(da, db, p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Empty() {
		t.Fatalf("%s: dumps differ\n%s", step, rep.String())
	}
	const ops = `SELECT jsonb_build_object('type', operation_type, 'status', status,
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
}

// py calls a cascade oracle function on side A; a Python exception comes back as err.
func (p *cascadePair) pyCall(t *testing.T, ctx context.Context, fn string, args map[string]any) (any, error) {
	t.Helper()
	args["database_url"] = p.dbA
	raw, err := p.py.Call(ctx, fn, args)
	var oe *oracle.Error
	if errors.As(err, &oe) {
		return nil, err
	}
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v, nil
}

func asJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// same fails unless Python and Go agree: equal JSON results, or the same exception class and text.
func same(t *testing.T, step string, pyV any, pyErr error, goV any, goErr error) {
	t.Helper()
	if pyErr != nil || goErr != nil {
		var oe *oracle.Error
		if pyErr == nil || goErr == nil || !errors.As(pyErr, &oe) {
			t.Fatalf("%s: python %v / %v, go %v / %v", step, pyV, pyErr, goV, goErr)
		}
		classes := map[string]string{"OperationValidationError": "*engine.ErrValidation", "ValueError": "*engine.ErrValue"}
		if classes[oe.Class] != fmt.Sprintf("%T", goErr) || oe.Msg != goErr.Error() {
			t.Fatalf("%s: python %s: %s, go %T: %v", step, oe.Class, oe.Msg, goErr, goErr)
		}
		return
	}
	if g := asJSON(t, goV); !reflect.DeepEqual(pyV, g) {
		pb, _ := json.Marshal(pyV)
		gb, _ := json.Marshal(g)
		t.Fatalf("%s: results differ\npython %s\ngo     %s", step, pb, gb)
	}
}

// resultDict is a submit result shaped as the Python dict, the operation id reduced to whether
// there is one (the ids are random on both sides).
func resultDict(r *submit.Result) map[string]any {
	if r == nil {
		return nil
	}
	if r.Paused {
		return map[string]any{"paused": true}
	}
	out := map[string]any{"operation_id": r.OperationID != ""}
	if r.Deduplicated {
		out["deduplicated"] = true
	}
	if r.NoWork {
		out["no_work"] = true
	}
	return out
}

type txStep map[string]any

func uuids(t *testing.T, v any) []uuid.UUID {
	t.Helper()
	var out []uuid.UUID
	for _, s := range v.([]string) {
		out = append(out, uuid.MustParse(s))
	}
	return out
}

// goTx runs steps in one Go transaction on side B, as cascade.tx does on side A.
func (p *cascadePair) goTx(t *testing.T, ctx context.Context, steps []txStep) map[string]any {
	t.Helper()
	c, err := p.e.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	changes := history.NewObservationChanges()
	var results []any
	errRollback := errors.New("rollback")
	err = c.Transaction(ctx, func(ctx context.Context) error {
		for _, s := range steps {
			var n int
			var err error
			switch s["op"] {
			case "sweep":
				n, err = p.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bank, uuids(t, s["fact_ids"]), changes)
				results = append(results, n)
			case "sweep_store":
				n, err = p.store.DeleteStaleObservations(ctx, c.Conn, bank, uuids(t, s["fact_ids"]), uuids(t, s["also_lock"]), changes)
				results = append(results, n)
			case "relink":
				inc, _ := s["include_affected"].(bool)
				n, err = p.store.EnqueueRelinkVictims(ctx, c.Conn, bank, uuids(t, s["unit_ids"]), inc)
				results = append(results, n)
			case "prune":
				n, err = p.store.EnqueueEntityPruneCandidates(ctx, c.Conn, bank, uuids(t, s["unit_ids"]))
				results = append(results, n)
			case "links":
				keep, _ := s["keep"].([]string)
				err = p.store.DeleteUnitLinks(ctx, c.Conn, bank, uuids(t, s["unit_ids"]), keep)
				results = append(results, nil)
			case "sql":
				_, err = c.Exec(ctx, s["sql"].(string))
				results = append(results, nil)
			case "fail":
				return errRollback
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errRollback) {
		results = append(results, map[string]any{"error": "rollback"})
	} else if err != nil {
		t.Fatal(err)
	}
	removed := map[string]any{}
	for _, id := range changes.Removed.IDs() {
		src, _ := changes.Removed.Get(id)
		removed[id] = src
	}
	return map[string]any{"results": results, "removed": removed, "swept": changes.SweptFactIDs()}
}

func (p *cascadePair) tx(t *testing.T, ctx context.Context, name string, steps ...txStep) {
	t.Helper()
	p.next(t)
	pySteps := make([]any, len(steps))
	for i, s := range steps {
		pySteps[i] = map[string]any(s)
	}
	pyV, pyErr := p.pyCall(t, ctx, "cascade.tx", map[string]any{"bank_id": bank, "steps": pySteps})
	goV := p.goTx(t, ctx, steps)
	same(t, name, pyV, pyErr, goV, nil)
	p.check(t, ctx, name)
}

func idList(ids []string) string {
	return "ARRAY['" + strings.Join(ids, "','") + "']::uuid[]"
}

// TestCascadePrimitivesVsPython calls each deletion-cascade primitive in Go on side B and in the
// reference through the cascade oracle on side A, on the phase-1 seed (facts, observations from
// consolidation, synthetic mental models citing them), and compares the results, the hsdump and
// the operations created after every step.
func TestCascadePrimitivesVsPython(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	p := newCascadePair(t, ctx)
	rc := &engine.RequestContext{Internal: true}
	p.check(t, ctx, "seed")

	// Vector-index maintenance: no work at both supported thresholds, and no row.
	for _, minRows := range []int{0, 1000000000} {
		for _, grew := range []bool{true, false} {
			p.next(t)
			pyV, pyErr := p.pyCall(t, ctx, "cascade.submit_vector_index_maintenance",
				map[string]any{"bank_id": bank, "min_rows": minRows, "grew": grew})
			p.e.Config.Static.VectorIndexMinRows = minRows
			r, err := submit.VectorIndexMaintenance(ctx, p.e, rc, bank, grew)
			same(t, fmt.Sprintf("vector-index-%d", minRows), pyV, pyErr, resultDict(r), err)
		}
	}
	p.e.Config.Static.VectorIndexMinRows = 0
	p.check(t, ctx, "vector-index")

	gm := func(name, bankID string, excludes *string, force bool, pyExcludes *string) {
		t.Helper()
		p.next(t)
		args := map[string]any{"bank_id": bankID, "force_sweep": force}
		if pyExcludes != nil {
			args["dedupe_excludes_operation_id"] = *pyExcludes
		}
		pyV, pyErr := p.pyCall(t, ctx, "cascade.submit_graph_maintenance", args)
		r, err := submit.GraphMaintenance(ctx, p.e, rc, bankID, excludes, force)
		same(t, name, pyV, pyErr, resultDict(r), err)
		p.check(t, ctx, name)
	}
	gm("gm-empty-queues", bank, nil, false, nil)
	gm("gm-missing-bank", "p1-none", nil, false, nil)
	gm("gm-missing-bank-forced", "p1-none", nil, true, nil)

	cons := func(name, bankID string, o submit.ConsolidationOptions) {
		t.Helper()
		p.next(t)
		args := map[string]any{"bank_id": bankID, "caller_requested": o.CallerRequested}
		if o.ObservationScopes != nil {
			args["observation_scopes"] = o.ObservationScopes
		}
		if o.PendingRefreshTags != nil {
			args["pending_refresh_tags"] = o.PendingRefreshTags
		}
		pyV, pyErr := p.pyCall(t, ctx, "cascade.submit_consolidation", args)
		r, err := submit.Consolidation(ctx, p.e, rc, bankID, o)
		same(t, name, pyV, pyErr, resultDict(r), err)
		p.check(t, ctx, name)
	}
	cons("consolidation-missing-bank", "p1-none", submit.ConsolidationOptions{})

	trip := p.ids(t, ctx, `SELECT id::text FROM public.memory_units WHERE bank_id = 'p1-docs'
		AND document_id = 'trip-notes' AND fact_type IN ('world', 'experience') ORDER BY id`)
	journal := p.ids(t, ctx, `SELECT id::text FROM public.memory_units WHERE bank_id = 'p1-docs'
		AND document_id = 'journal/2026/02' AND fact_type IN ('world', 'experience') ORDER BY id`)
	session := p.ids(t, ctx, `SELECT id::text FROM public.memory_units WHERE bank_id = 'p1-docs'
		AND document_id = 'session-log' AND fact_type IN ('world', 'experience') ORDER BY id`)
	kitchen := p.ids(t, ctx, `SELECT id::text FROM public.memory_units WHERE bank_id = 'p1-docs'
		AND document_id = 'rezept-kuchen' AND fact_type = 'world' ORDER BY text LIMIT 1`)

	// Observations standing on trip notes and on another document, so a sweep leaves survivors.
	p.exec(t, ctx, `UPDATE public.memory_units SET source_memory_ids = source_memory_ids ||
		ARRAY(SELECT id FROM public.memory_units WHERE bank_id = 'p1-docs' AND document_id = 'work-memo'
		      AND fact_type = 'world' ORDER BY text LIMIT 2)
		WHERE id IN (SELECT id FROM public.memory_units WHERE bank_id = 'p1-docs' AND fact_type = 'observation'
		             AND source_memory_ids && `+idList(trip)+` ORDER BY text LIMIT 2)`)
	p.check(t, ctx, "multi-source")

	// A document delete's order: sweep, relink victims, entity prune, links, the rows, sweep again.
	p.tx(t, ctx, "delete-trip-notes",
		txStep{"op": "sweep", "fact_ids": trip},
		txStep{"op": "relink", "unit_ids": trip},
		txStep{"op": "prune", "unit_ids": trip},
		txStep{"op": "links", "unit_ids": trip},
		txStep{"op": "sql", "sql": "DELETE FROM public.memory_units WHERE id = ANY(" + idList(trip) + ")"},
		txStep{"op": "sweep", "fact_ids": trip})
	p.tx(t, ctx, "rolled-back",
		txStep{"op": "relink", "unit_ids": session, "include_affected": true},
		txStep{"op": "prune", "unit_ids": session},
		txStep{"op": "sweep", "fact_ids": session},
		txStep{"op": "fail"})
	p.tx(t, ctx, "edit-journal",
		txStep{"op": "sweep", "fact_ids": []string{}},
		txStep{"op": "sweep_store", "fact_ids": []string{}, "also_lock": journal},
		txStep{"op": "relink", "unit_ids": journal, "include_affected": true},
		txStep{"op": "relink", "unit_ids": journal[:1]},
		txStep{"op": "links", "unit_ids": journal, "keep": []string{"caused_by", "causes"}},
		txStep{"op": "prune", "unit_ids": []string{}})
	p.tx(t, ctx, "delete-session-log",
		txStep{"op": "sweep_store", "fact_ids": session, "also_lock": journal[:1]},
		txStep{"op": "prune", "unit_ids": session},
		txStep{"op": "prune", "unit_ids": session},
		txStep{"op": "links", "unit_ids": session},
		txStep{"op": "sql", "sql": "DELETE FROM public.memory_units WHERE id = ANY(" + idList(session) + ")"})

	// Graph maintenance with work queued: new, deduplicated, its own successor, forced, processing.
	gm("gm-new", bank, nil, false, nil)
	gm("gm-dedupe", bank, nil, false, nil)
	opA, opB := p.newestOp(t, ctx, p.dbA, "graph_maintenance"), p.newestOp(t, ctx, p.dbB, "graph_maintenance")
	gm("gm-successor", bank, &opB, false, &opA)
	gm("gm-forced", bank, nil, true, nil)
	p.exec(t, ctx, `UPDATE public.async_operations SET status = 'processing'
		WHERE bank_id = 'p1-docs' AND operation_type = 'graph_maintenance' AND status = 'pending'`)
	gm("gm-processing", bank, nil, false, nil)

	// Consolidation: bank dedupe, refresh-tag merge, scoped runs, caller-requested.
	cons("consolidation-unscoped", bank, submit.ConsolidationOptions{})
	cons("consolidation-tags", bank, submit.ConsolidationOptions{PendingRefreshTags: []string{"travel", "kitchen"}})
	cons("consolidation-tags-merge", bank, submit.ConsolidationOptions{PendingRefreshTags: []string{"kitchen", "work"}})
	cons("consolidation-tags-same", bank, submit.ConsolidationOptions{PendingRefreshTags: []string{"work"}})
	cons("consolidation-tags-empty", bank, submit.ConsolidationOptions{PendingRefreshTags: []string{}})
	cons("consolidation-scoped", bank, submit.ConsolidationOptions{ObservationScopes: [][]string{{"travel"}, {"kitchen", "x"}}})
	cons("consolidation-scoped-again", bank, submit.ConsolidationOptions{ObservationScopes: [][]string{{"travel"}, {"kitchen", "x"}}})
	cons("consolidation-scoped-empty", bank, submit.ConsolidationOptions{ObservationScopes: [][]string{}})
	cons("consolidation-caller", "p1-other", submit.ConsolidationOptions{CallerRequested: true})
	cons("consolidation-caller-again", "p1-other", submit.ConsolidationOptions{CallerRequested: true})

	retracted := func(name string) {
		t.Helper()
		p.next(t)
		pyV, pyErr := p.pyCall(t, ctx, "cascade.retracted_refresh", map[string]any{"bank_id": bank})
		n := submit.RefreshesForRetractedGrounding(ctx, p.e, rc, bank)
		same(t, name, pyV, pyErr, n, nil)
		p.check(t, ctx, name)
	}
	// The sweep reset survivors' consolidated_at: consolidation is pending, nothing is queued.
	retracted("retracted-pending")
	p.exec(t, ctx, `UPDATE public.memory_units SET consolidated_at = '2026-02-21 00:00:00+00'
		WHERE bank_id = 'p1-docs' AND consolidated_at IS NULL`)
	retracted("retracted-trip")
	retracted("retracted-again")
	p.tx(t, ctx, "delete-kitchen-fact",
		txStep{"op": "sweep", "fact_ids": kitchen},
		txStep{"op": "sql", "sql": "DELETE FROM public.memory_units WHERE id = ANY(" + idList(kitchen) + ")"})
	p.exec(t, ctx, `UPDATE public.memory_units SET consolidated_at = '2026-02-21 00:00:00+00'
		WHERE bank_id = 'p1-docs' AND consolidated_at IS NULL`)
	retracted("retracted-kitchen")
	p.exec(t, ctx, `UPDATE public.banks SET config = jsonb_set(COALESCE(config, '{}'::jsonb), '{enable_observations}', 'false')
		WHERE bank_id = 'p1-docs'`)
	p.exec(t, ctx, `UPDATE public.memory_units SET consolidated_at = NULL
		WHERE bank_id = 'p1-docs' AND document_id = 'work-memo'`)
	retracted("retracted-observations-off")
	p.exec(t, ctx, `INSERT INTO public.mental_models (id, bank_id, name, source_query, content, reflect_response, trigger)
		VALUES ('mm-bad', 'p1-docs', 'Bad grounding', 'q', 'c', '"not an object"', '{"refresh_after_consolidation": true}')`)
	retracted("retracted-bad-grounding")
	p.exec(t, ctx, `DELETE FROM public.mental_models WHERE id = 'mm-bad'`)

	refresh := func(name, bankID, mm string, o submit.RefreshOptions) {
		t.Helper()
		p.next(t)
		args := map[string]any{"bank_id": bankID, "mental_model_id": mm, "skip_if_in_flight": o.SkipIfInFlight,
			"automatic": o.Automatic}
		if o.Mode != "" {
			args["mode"] = o.Mode
		}
		pyV, pyErr := p.pyCall(t, ctx, "cascade.submit_refresh", args)
		r, err := submit.RefreshMentalModel(ctx, p.e, rc, bankID, mm, o)
		same(t, name, pyV, pyErr, resultDict(r), err)
		p.check(t, ctx, name)
	}
	refresh("refresh-missing-model", bank, "mm-none", submit.RefreshOptions{})
	refresh("refresh-missing-bank", "p1-none", "mm-trip", submit.RefreshOptions{})
	refresh("refresh-manual", bank, "mm-manual", submit.RefreshOptions{})
	refresh("refresh-manual-full", bank, "mm-manual", submit.RefreshOptions{Mode: "full"})
	refresh("refresh-manual-full-again", bank, "mm-manual", submit.RefreshOptions{Mode: "full"})
	p.exec(t, ctx, `UPDATE public.async_operations SET next_retry_at = '2026-03-02 00:00:00+00',
		task_payload = task_payload || '{"_automatic": true}'
		WHERE bank_id = 'p1-docs' AND operation_type = 'refresh_mental_model' AND status = 'pending'
		  AND task_payload->>'mental_model_id' = 'mm-manual'`)
	refresh("refresh-manual-parked", bank, "mm-manual", submit.RefreshOptions{})
	refresh("refresh-trip-automatic", bank, "mm-trip", submit.RefreshOptions{Automatic: true, SkipIfInFlight: true})
	p.exec(t, ctx, `UPDATE public.async_operations SET status = 'processing'
		WHERE bank_id = 'p1-docs' AND operation_type = 'refresh_mental_model' AND task_payload->>'mental_model_id' = 'mm-trip'`)
	refresh("refresh-trip-processing", bank, "mm-trip", submit.RefreshOptions{})
	refresh("refresh-trip-processing-skip", bank, "mm-trip", submit.RefreshOptions{SkipIfInFlight: true})
	p.exec(t, ctx, `UPDATE public.mental_models SET last_refresh_failed_at = '2026-02-21 00:00:00+00' WHERE id = 'mm-kitchen'`)
	refresh("refresh-paused-automatic", bank, "mm-kitchen", submit.RefreshOptions{Automatic: true})
	refresh("refresh-paused-explicit", bank, "mm-kitchen", submit.RefreshOptions{Mode: "full"})

	// Document events onto the newest consolidation of each side.
	events := func(name string, opA, opB string, evs ...history.Event) {
		t.Helper()
		p.next(t)
		pyEvents := make([]any, len(evs))
		for i, e := range evs {
			text, err := pyjson.Dumps(e.ToMap(), pyjson.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(text), &pyEvents[i]); err != nil {
				t.Fatal(err)
			}
		}
		args := map[string]any{"events": pyEvents}
		if opA != "" {
			args["operation_id"] = opA
		}
		pyV, pyErr := p.pyCall(t, ctx, "cascade.append_events", args)
		history.AppendOperationEvents(ctx, p.e, opB, evs)
		same(t, name, pyV, pyErr, nil, nil)
		p.check(t, ctx, name)
	}
	cA, cB := p.newestOp(t, ctx, p.dbA, "consolidation"), p.newestOp(t, ctx, p.dbB, "consolidation")
	p.next(t)
	retag := history.NewEvent(p.e.Clock, "trip-notes", history.KindRetag)
	retag.ObservationsRemoved = history.SampleOf([]string{trip[1], trip[0], trip[1]})
	events("events-retag", cA, cB, retag)
	deleted := history.NewEvent(p.e.Clock, "session-log", history.KindFactDeleted)
	deleted.FactID = &session[0]
	deleted.FactsRemoved = 1
	deleted.CreatedAt = p.now(t).Add(1500 * time.Microsecond)
	events("events-append", cA, cB, deleted, history.NewEvent(p.e.Clock, "trip-notes", history.KindObservationsCleared))
	missing := "00000000-0000-4000-8000-000000000999"
	events("events-missing-operation", missing, missing, retag)
	events("events-bad-id", "not-a-uuid", "not-a-uuid", retag)
	events("events-none", cA, cB)
	events("events-no-operation", "", "", retag)
}

//go:build integration

package documents_test

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/documents"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

const bulkSchema = "bulkdel_it"

type bulkEnv struct {
	t   *testing.T
	e   *engine.Engine
	svc *documents.Service
	rc  *engine.RequestContext
}

func openBulk(t *testing.T) *bulkEnv {
	t.Helper()
	ctx := context.Background()
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + bulkSchema, "HINDSIGHT_API_LLM_PROVIDER=mock"})
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{bulkSchema}, Configured: bulkSchema, Dim: 3, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.OptionsFromConfig(&cfg.Static, url, "bulk-delete-it"))
	if err != nil {
		t.Fatal(err)
	}
	v := &bulkEnv{t: t, e: engine.New(cfg, p, nil, clock.Real{}), rc: &engine.RequestContext{Internal: true}}
	t.Cleanup(v.e.Close)
	v.svc = documents.New(v.e, banks.New(v.e))
	v.exec("DELETE FROM banks")
	v.exec("DELETE FROM async_operations")
	return v
}

func (v *bulkEnv) exec(sql string, args ...any) {
	v.t.Helper()
	c, err := v.e.Pool.Acquire(context.Background())
	if err != nil {
		v.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), "SET search_path TO "+bulkSchema+", public"); err != nil {
		v.t.Fatal(err)
	}
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		v.t.Fatalf("%s: %v", sql, err)
	}
}

func (v *bulkEnv) count(sql string, args ...any) int {
	v.t.Helper()
	c, err := v.e.Pool.Acquire(context.Background())
	if err != nil {
		v.t.Fatal(err)
	}
	defer c.Release()
	var n int
	if err := c.QueryRow(context.Background(), strings.ReplaceAll(sql, "@", bulkSchema+"."), args...).Scan(&n); err != nil {
		v.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (v *bulkEnv) bank() string {
	id := "bulk-del-" + ids.NewHex()[:8]
	v.exec("INSERT INTO banks (bank_id, name) VALUES ($1, $1)", id)
	return id
}

// document is a document with one consolidated world fact; it returns the fact's id.
func (v *bulkEnv) document(bankID, docID string, docTags []string, metadata map[string]string) uuid.UUID {
	var params any
	if metadata != nil {
		b, _ := json.Marshal(map[string]any{"metadata": metadata})
		params = string(b)
	}
	if docTags == nil {
		docTags = []string{}
	}
	v.exec("INSERT INTO documents (id, bank_id, tags, retain_params) VALUES ($1, $2, $3, $4::jsonb)", docID, bankID, docTags, params)
	unit := ids.NewUUID()
	v.exec("INSERT INTO memory_units (id, bank_id, document_id, text, fact_type, consolidated_at) VALUES ($1, $2, $3, $4, 'world', now())",
		unit, bankID, docID, "fact of "+docID)
	return unit
}

func (v *bulkEnv) observation(bankID string, sources ...uuid.UUID) {
	srcs := make([]string, len(sources))
	for i, s := range sources {
		srcs[i] = s.String()
	}
	v.exec("INSERT INTO memory_units (bank_id, text, fact_type, source_memory_ids) VALUES ($1, 'obs', 'observation', $2::uuid[])", bankID, srcs)
}

// seedIssueCase is the issue's acceptance case: X cites A, B and C; Y cites A and C.
func (v *bulkEnv) seedIssueCase(bankID string) {
	a := v.document(bankID, "A", nil, nil)
	b := v.document(bankID, "B", nil, nil)
	c := v.document(bankID, "C", nil, nil)
	v.observation(bankID, a, b, c)
	v.observation(bankID, a, c)
}

func (v *bulkEnv) docIDs(bankID string) []string {
	res, err := v.svc.List(context.Background(), v.rc, documents.ListQuery{BankID: bankID, Limit: 100, TagsMatch: tags.AnyStrict, Offset: big.NewInt(0)})
	if err != nil {
		v.t.Fatal(err)
	}
	var out []string
	for _, d := range res.Items {
		out = append(out, d.ID)
	}
	slices.Sort(out)
	return out
}

func (v *bulkEnv) units(bankID, factType, extra string) int {
	return v.count("SELECT count(*) FROM @memory_units WHERE bank_id = $1 AND fact_type = $2"+extra, bankID, factType)
}

func (v *bulkEnv) ops(bankID, opType string) int {
	return v.count("SELECT count(*) FROM @async_operations WHERE bank_id = $1 AND operation_type = $2", bankID, opType)
}

var issueCounts = documents.DeleteCounts{Documents: 2, MemoryUnits: 2, Observations: 2, SourcesRequeued: 1}

func selIDs(l ...string) pg.DocumentSelector {
	return pg.DocumentSelector{DocumentIDs: l, TagsMatch: tags.AnyStrict}
}

// Upstream test_bulk_document_delete.py::test_dry_run_counts_shared_observations_once_and_changes_nothing.
func TestBulkDeleteDryRunCountsSharedObservationsOnce(t *testing.T) {
	v := openBulk(t)
	bank := v.bank()
	v.seedIssueCase(bank)
	got, err := v.svc.PreviewDelete(context.Background(), v.rc, bank, selIDs("A", "B"))
	if err != nil || got != issueCounts {
		t.Fatalf("counts %+v, err %v", got, err)
	}
	if d := v.docIDs(bank); !slices.Equal(d, []string{"A", "B", "C"}) {
		t.Errorf("documents %v", d)
	}
	if n := v.units(bank, "world", " AND consolidated_at IS NOT NULL"); n != 3 {
		t.Errorf("%d consolidated facts", n)
	}
	if n := v.units(bank, "observation", ""); n != 2 {
		t.Errorf("%d observations", n)
	}
}

// Upstream test_delete_reports_the_dry_run_counts_whatever_the_batching.
func TestBulkDeleteCountsWhateverTheBatching(t *testing.T) {
	for _, size := range []int{1, 100} {
		v := openBulk(t)
		old := documents.BulkDeleteBatch
		documents.BulkDeleteBatch = size
		t.Cleanup(func() { documents.BulkDeleteBatch = old })
		bank := v.bank()
		v.seedIssueCase(bank)
		got, err := v.svc.DeleteMany(context.Background(), v.rc, bank, selIDs("A", "B"), "")
		if err != nil || got != issueCounts {
			t.Fatalf("batch %d: counts %+v, err %v", size, got, err)
		}
		if d := v.docIDs(bank); !slices.Equal(d, []string{"C"}) {
			t.Errorf("batch %d: documents %v", size, d)
		}
		if n := v.units(bank, "observation", ""); n != 0 {
			t.Errorf("batch %d: %d observations", size, n)
		}
		if n := v.units(bank, "world", ""); n != 1 {
			t.Errorf("batch %d: %d facts", size, n)
		}
		if n := v.units(bank, "world", " AND consolidated_at IS NULL"); n != 1 {
			t.Errorf("batch %d: %d pending facts", size, n)
		}
		if g, c := v.ops(bank, "graph_maintenance"), v.ops(bank, "consolidation"); g != 1 || c != 1 {
			t.Errorf("batch %d: %d graph maintenance and %d consolidation operations, want 1 each", size, g, c)
		}
		again, err := v.svc.DeleteMany(context.Background(), v.rc, bank, selIDs("A", "B"), "")
		if err != nil || again != (documents.DeleteCounts{}) {
			t.Errorf("batch %d: re-send %+v, err %v", size, again, err)
		}
		if g := v.ops(bank, "graph_maintenance"); g != 1 {
			t.Errorf("batch %d: %d graph maintenance operations after the re-send", size, g)
		}
	}
}

// Upstream test_bulk_delete_leaves_the_same_ids_in_another_bank_alone.
func TestBulkDeleteLeavesAnotherBankAlone(t *testing.T) {
	v := openBulk(t)
	first, second := v.bank(), v.bank()
	v.seedIssueCase(first)
	v.seedIssueCase(second)
	if got, err := v.svc.DeleteMany(context.Background(), v.rc, first, selIDs("A", "B"), ""); err != nil || got != issueCounts {
		t.Fatalf("counts %+v, err %v", got, err)
	}
	if d := v.docIDs(first); !slices.Equal(d, []string{"C"}) {
		t.Errorf("first bank %v", d)
	}
	if d := v.docIDs(second); !slices.Equal(d, []string{"A", "B", "C"}) {
		t.Errorf("second bank %v", d)
	}
	if n := v.units(second, "world", " AND consolidated_at IS NOT NULL"); n != 3 {
		t.Errorf("second bank: %d consolidated facts", n)
	}
	if n := v.units(second, "observation", ""); n != 2 {
		t.Errorf("second bank: %d observations", n)
	}
}

// Upstream test_filters_select_by_prefix_tags_metadata_and_ids.
func TestBulkDeleteFilters(t *testing.T) {
	v := openBulk(t)
	bank := v.bank()
	v.document(bank, "git:1", []string{"repo"}, map[string]string{"source": "git-diff"})
	v.document(bank, "git:2", []string{"repo"}, map[string]string{"source": "git-log"})
	v.document(bank, "gitlog:x", []string{"other"}, nil)
	v.document(bank, "a_1", nil, nil)
	v.document(bank, "ab", nil, nil)
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		name string
		sel  pg.DocumentSelector
		want int
	}{
		{"prefix git:", pg.DocumentSelector{IDPrefix: str("git:")}, 2},
		{"prefix git", pg.DocumentSelector{IDPrefix: str("git")}, 3},
		{"literal underscore", pg.DocumentSelector{IDPrefix: str("a_")}, 1},
		{"tags", pg.DocumentSelector{Tags: []string{"repo"}}, 2},
		{"metadata", pg.DocumentSelector{Metadata: map[string]string{"source": "git-diff"}}, 1},
		{"prefix and metadata", pg.DocumentSelector{IDPrefix: str("git"), Metadata: map[string]string{"source": "git-log"}}, 1},
		{"ids", pg.DocumentSelector{DocumentIDs: []string{"git:1", "ab", "missing"}}, 2},
		{"ids and prefix", pg.DocumentSelector{DocumentIDs: []string{"git:1", "ab"}, IDPrefix: str("git:")}, 1},
	} {
		c.sel.TagsMatch = tags.AnyStrict
		got, err := v.svc.PreviewDelete(context.Background(), v.rc, bank, c.sel)
		if err != nil || got.Documents != c.want {
			t.Errorf("%s: %d documents, err %v; want %d", c.name, got.Documents, err, c.want)
		}
	}
	_, err := v.svc.PreviewDelete(context.Background(), v.rc, bank, pg.DocumentSelector{TagsMatch: tags.AnyStrict})
	var ve *engine.ErrValue
	if !errors.As(err, &ve) || ve.Msg != documents.EmptySelectorMsg {
		t.Errorf("empty selector: %v", err)
	}
}

// The operation's result_metadata carries the counts and the selection size (test_http_dry_run_and_async_delete).
func TestBulkDeleteRecordsProgress(t *testing.T) {
	v := openBulk(t)
	bank := v.bank()
	v.seedIssueCase(bank)
	res, err := v.svc.SubmitDelete(context.Background(), v.rc, bank, selIDs("A", "B"))
	if err != nil {
		t.Fatal(err)
	}
	if n := v.count("SELECT count(*) FROM @async_operations WHERE operation_id = $1 AND task_payload->'selector'->'document_ids' = '[\"A\", \"B\"]'::jsonb AND task_payload->'selector'->>'tags_match' = 'any_strict'", res.OperationID); n != 1 {
		t.Fatalf("operation payload not stored")
	}
	if _, err := v.svc.DeleteMany(context.Background(), v.rc, bank, selIDs("A", "B"), res.OperationID); err != nil {
		t.Fatal(err)
	}
	want := `{"documents": 2, "memory_units": 2, "observations": 2, "sources_requeued": 1, "documents_selected": 2}`
	if n := v.count("SELECT count(*) FROM @async_operations WHERE operation_id = $1 AND jsonb_contains(result_metadata, $2::jsonb)", res.OperationID, want); n != 1 {
		t.Errorf("result_metadata lacks %s", want)
	}
	if _, err := v.svc.SubmitDelete(context.Background(), v.rc, "no-such-bank", selIDs("A")); err == nil || !strings.Contains(err.Error(), "Bank 'no-such-bank' not found") {
		t.Errorf("missing bank: %v", err)
	}
}

//go:build integration

package consolidation

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	obshistory "github.com/nkopylov/hindsight-go-port/internal/observations/history"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const applySchema = "consolidation_apply_it"

type applyEnv struct {
	t     *testing.T
	e     *engine.Engine
	store *pg.Store
	rc    *engine.RequestContext
}

func newApplyEnv(t *testing.T) *applyEnv {
	t.Helper()
	ctx := context.Background()
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + applySchema, "HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false"})
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{applySchema}, Configured: applySchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
	opts.MinSize, opts.MaxSize = 1, 6
	db, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, db, nil, clock.Real{})
	t.Cleanup(e.Close)
	return &applyEnv{t: t, e: e, store: pg.New(e.Names), rc: &engine.RequestContext{Internal: true}}
}

func (a *applyEnv) exec(sql string, args ...any) {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		a.t.Fatal(err)
	}
}

func (a *applyEnv) strings(sql string, args ...any) []string {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(context.Background(), sql, args...)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func (a *applyEnv) table(name string) string { return fq.StoreTableExplicit(name, applySchema) }

func (a *applyEnv) bank(prefix string) string {
	id := prefix + "-" + ids.NewUUID().String()[:8]
	a.exec("INSERT INTO "+a.table("banks")+" (bank_id, name) VALUES ($1, $1)", id)
	return id
}

func (a *applyEnv) insertFact(bankID, text string, tagList []string) string {
	if tagList == nil {
		tagList = []string{}
	}
	id := ids.NewUUID().String()
	a.exec(`INSERT INTO `+a.table("memory_units")+` (id, bank_id, text, fact_type, tags, observation_scopes, created_at)
        VALUES ($1, $2, $3, 'experience', $4, $5::jsonb, now())`, id, bankID, text, tagList, "null")
	return id
}

func (a *applyEnv) insertObservation(bankID, text string, sources []string) string {
	id := ids.NewUUID().String()
	a.exec(`INSERT INTO `+a.table("memory_units")+` (id, bank_id, text, fact_type, source_memory_ids, proof_count, event_date)
        VALUES ($1, $2, $3, 'observation', $4::uuid[], $5, now())`, id, bankID, text, sources, len(sources))
	return id
}

func (a *applyEnv) observations(bankID string) []string {
	return a.strings("SELECT text FROM "+a.table("memory_units")+" WHERE bank_id = $1 AND fact_type = 'observation' ORDER BY text", bankID)
}

func (a *applyEnv) pending(bankID string) []string {
	return a.strings("SELECT text FROM "+a.table("memory_units")+" WHERE bank_id = $1 AND fact_type = 'experience' "+
		"AND consolidated_at IS NULL AND consolidation_failed_at IS NULL ORDER BY text", bankID)
}

// memories reads the bank's pending facts as a batch does.
func (a *applyEnv) memories(bankID string) []Memory {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	ms, err := a.store.FindUnconsolidated(context.Background(), c.Conn, bankID, []string{"experience", "world"}, 100, nil)
	if err != nil {
		a.t.Fatal(err)
	}
	out := make([]Memory, len(ms))
	for i, m := range ms {
		out[i] = Memory{ID: m.UnitID, Text: m.Text, Tags: m.Tags, EventDate: m.EventDate, OccurredStart: m.OccurredStart,
			OccurredEnd: m.OccurredEnd, MentionedAt: m.MentionedAt, UpdatedAt: m.UpdatedAt}
	}
	return out
}

type wideEmbed struct{}

func (wideEmbed) Embed(_ context.Context, texts []string, _ embeddings.InputType) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i := range texts {
		v := make([]float64, 1536)
		v[i%1536] = 1
		out[i] = v
	}
	return out, nil
}

// pass is a Pass on the test database whose recall returns pool and whose LLM answers result.
func (a *applyEnv) pass(bankID string, pool []*recall.RetrievalResult, result *BatchLLMResult) *Pass {
	facts := make([]pipeline.Fact, len(pool))
	for i, o := range pool {
		facts[i] = pipeline.Fact{RetrievalResult: o, SourceFactIDs: o.SourceMemoryIDs}
	}
	cfg := dedupConfig(1.0)
	cfg.HistoryEnabled, cfg.HistoryMaxEntries = true, 50
	st := &a.e.Config.Static
	return &Pass{BankID: bankID, RC: a.rc, Config: cfg, LLM: &fakeLLM{}, DedupLLM: &fakeLLM{}, Embed: wideEmbed{},
		Recall: func(context.Context, pipeline.Request) (*pipeline.Result, error) {
			return &pipeline.Result{Facts: facts}, nil
		},
		Store: a.store, Writes: a.store, Clock: clock.Real{},
		Acquire: func(ctx context.Context) (*tx.Conn, func(), error) {
			c, err := a.e.Pool.AcquireWithRetry(ctx, time.Duration(st.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
			if err != nil {
				return nil, nil, err
			}
			return c.Conn, c.Release, nil
		},
		AssertBankAlive: banks.New(a.e).AssertJobBankAlive,
		consolidate:     func(context.Context, *Batcher, []BatchMemory) (*BatchLLMResult, error) { return result, nil },
	}
}

func createPerFact(memories []Memory, text string) *BatchLLMResult {
	r := emptyResult()
	for _, m := range memories {
		t := text
		if t == "" {
			t = "Observation about " + m.Text
		}
		r.Creates = append(r.Creates, &core.CreateAction{Text: t, SourceFactIDs: []string{m.ID}})
	}
	return r
}

type insertFails struct {
	*pg.Store
}

var errMidBatch = errors.New("write failed mid-batch")

func (insertFails) InsertObservation(context.Context, *tx.Conn, pg.TextSearch, string, pg.NewObservation) (string, error) {
	return "", errMidBatch
}

func observationResult(a *applyEnv, bankID, id string) *recall.RetrievalResult {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	ms, err := a.store.GetMemories(context.Background(), c.Conn, bankID, []string{id})
	if err != nil || len(ms) != 1 {
		a.t.Fatalf("observation %s: %v", id, err)
	}
	m := ms[0]
	return &recall.RetrievalResult{ID: m.UnitID, Text: m.Text, FactType: m.FactType, Tags: m.Tags, SourceMemoryIDs: m.SourceMemoryIDs,
		OccurredStart: m.OccurredStart, OccurredEnd: m.OccurredEnd, MentionedAt: m.MentionedAt}
}

// test_consolidation_batch_atomicity.py::test_failed_create_rolls_back_the_delete_it_was_replacing
func testFailedCreateRollsBackTheDeleteItWasReplacing(t *testing.T, a *applyEnv) {
	ctx := context.Background()
	bankID := a.bank("atomic-del")
	a.insertFact(bankID, "Alice moved to Berlin", []string{"user:alice"})
	mems := a.memories(bankID)
	out, err := a.pass(bankID, nil, createPerFact(mems, "Alice lives in Berlin")).Process(ctx, mems, nil, []string{mems[0].ID})
	if err != nil || out.Results[0].Action != "created" {
		t.Fatalf("first batch: %+v %v", out, err)
	}
	if got := a.observations(bankID); !reflect.DeepEqual(got, []string{"Alice lives in Berlin"}) {
		t.Fatalf("observations %v", got)
	}
	obsID := a.strings("SELECT id::text FROM "+a.table("memory_units")+" WHERE bank_id = $1 AND fact_type = 'observation'", bankID)[0]
	a.insertFact(bankID, "Alice moved to Munich", []string{"user:alice"})
	mems = a.memories(bankID)
	r := emptyResult()
	r.Creates = []*core.CreateAction{{Text: "Alice lives in Munich", SourceFactIDs: []string{mems[0].ID}}}
	r.Deletes = []core.DeleteAction{{ObservationID: obsID}}
	p := a.pass(bankID, []*recall.RetrievalResult{observationResult(a, bankID, obsID)}, r)
	p.Writes = insertFails{a.store}
	if _, err := p.Process(ctx, mems, nil, []string{mems[0].ID}); !errors.Is(err, errMidBatch) {
		t.Fatalf("err %v", err)
	}
	if got := a.observations(bankID); !reflect.DeepEqual(got, []string{"Alice lives in Berlin"}) {
		t.Fatalf("observations after rollback %v", got)
	}
	if got := a.pending(bankID); !reflect.DeepEqual(got, []string{"Alice moved to Munich"}) {
		t.Fatalf("pending %v", got)
	}
}

// test_consolidation_batch_atomicity.py::test_failed_batch_does_not_stamp_consolidated_at
func testFailedBatchDoesNotStampConsolidatedAt(t *testing.T, a *applyEnv) {
	bankID := a.bank("atomic-stamp")
	for _, s := range []string{"Alice fact 0", "Alice fact 1", "Alice fact 2"} {
		a.insertFact(bankID, s, []string{"user:alice"})
	}
	mems := a.memories(bankID)
	stamp := make([]string, len(mems))
	for i, m := range mems {
		stamp[i] = m.ID
	}
	p := a.pass(bankID, nil, createPerFact(mems, ""))
	p.Writes = insertFails{a.store}
	if _, err := p.Process(context.Background(), mems, nil, stamp); !errors.Is(err, errMidBatch) {
		t.Fatalf("err %v", err)
	}
	if got := a.observations(bankID); len(got) != 0 {
		t.Fatalf("observations %v", got)
	}
	if got := a.pending(bankID); !reflect.DeepEqual(got, []string{"Alice fact 0", "Alice fact 1", "Alice fact 2"}) {
		t.Fatalf("pending %v", got)
	}
}

// test_consolidation_batch_atomicity.py::test_successful_batch_commits_observations_and_stamps
func testSuccessfulBatchCommitsObservationsAndStamps(t *testing.T, a *applyEnv) {
	bankID := a.bank("atomic-ok")
	a.insertFact(bankID, "Alice moved to Berlin", []string{"user:alice"})
	mems := a.memories(bankID)
	out, err := a.pass(bankID, nil, createPerFact(mems, "Alice lives in Berlin")).Process(context.Background(), mems, nil, []string{mems[0].ID})
	if err != nil || !reflect.DeepEqual(out.Results, []FactResult{{Action: "created"}}) {
		t.Fatalf("outcome %+v %v", out, err)
	}
	if got := a.observations(bankID); !reflect.DeepEqual(got, []string{"Alice lives in Berlin"}) {
		t.Fatalf("observations %v", got)
	}
	if got := a.pending(bankID); len(got) != 0 {
		t.Fatalf("pending %v", got)
	}
	tags := a.strings("SELECT unnest(tags) FROM "+a.table("memory_units")+" WHERE bank_id = $1 AND fact_type = 'observation'", bankID)
	proof := a.strings("SELECT proof_count::text FROM "+a.table("memory_units")+" WHERE bank_id = $1 AND fact_type = 'observation'", bankID)
	if !reflect.DeepEqual(tags, []string{"user:alice"}) || !reflect.DeepEqual(proof, []string{"1"}) {
		t.Fatalf("tags %v, proof_count %v", tags, proof)
	}
}

// test_consolidation_update_delete_same_observation.py::test_update_wins_over_delete_of_the_same_observation
func testUpdateWinsOverDeleteOfTheSameObservation(t *testing.T, a *applyEnv) {
	bankID := a.bank("test-upd-del")
	old := a.insertFact(bankID, "React is the user's favorite framework.", nil)
	a.exec("UPDATE "+a.table("memory_units")+" SET consolidated_at = now() WHERE id = $1", old)
	obsID := a.insertObservation(bankID, "React is the user's favorite framework.", []string{old})
	a.insertFact(bankID, "Svelte is the user's favorite framework.", nil)
	mems := a.memories(bankID)
	r := emptyResult()
	r.Updates = []*core.UpdateAction{{ObservationID: obsID, Text: "Svelte is the user's favorite framework; React was before.",
		SourceFactIDs: []string{mems[0].ID}}}
	r.Deletes = []core.DeleteAction{{ObservationID: obsID, Reason: "superseded"}}
	out, err := a.pass(bankID, []*recall.RetrievalResult{observationResult(a, bankID, obsID)}, r).
		Process(context.Background(), mems, nil, []string{mems[0].ID})
	if err != nil || out.Results[0].Action != "updated" || out.Deleted != 0 {
		t.Fatalf("outcome %+v %v", out, err)
	}
	if got := a.observations(bankID); !reflect.DeepEqual(got, []string{"Svelte is the user's favorite framework; React was before."}) {
		t.Fatalf("observations %v", got)
	}
	sources := a.strings("SELECT unnest(source_memory_ids)::text FROM "+a.table("memory_units")+" WHERE id = $1", obsID)
	if want := []string{old, mems[0].ID}; !reflect.DeepEqual(sources, want) {
		t.Fatalf("sources %v, want %v", sources, want)
	}
}

func historyEntry(i int) pg.ObservationHistorySnapshot {
	text := "v" + string(rune('0'+i))
	at := "2025-01-01T00:00:00Z"
	return pg.ObservationHistorySnapshot{PreviousText: &text, PreviousTags: []string{"tag" + string(rune('0'+i))},
		PreviousMentionedAt: &at, NewSourceMemoryIDs: []string{}}
}

func (a *applyEnv) appendHistory(bankID, obsID string, snap pg.ObservationHistorySnapshot, maxEntries int) {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	if err := a.store.AppendObservationHistory(context.Background(), c.Conn, bankID, obsID, snap, maxEntries); err != nil {
		a.t.Fatal(err)
	}
	var one int
	if err := c.QueryRow(context.Background(), "SELECT 1").Scan(&one); err != nil || one != 1 {
		a.t.Fatalf("connection after history write: %v", err)
	}
}

func (a *applyEnv) history(bankID, obsID string) []any {
	a.t.Helper()
	h, err := obshistory.New(a.e).Get(context.Background(), a.rc, bankID, obsID)
	if err != nil {
		a.t.Fatal(err)
	}
	return h
}

func field(v any, k string) any {
	x, _ := v.(*pyjson.OrderedMap).Get(k)
	return x
}

// test_observation_history.py::TestObservationHistory::test_append_read_and_cap
func testObservationHistoryAppendReadAndCap(t *testing.T, a *applyEnv) {
	bankID := a.bank("test-obs-hist")
	obsID := a.insertObservation(bankID, "current observation", nil)
	for i := 1; i <= 5; i++ {
		a.appendHistory(bankID, obsID, historyEntry(i), 3)
	}
	h := a.history(bankID, obsID)
	var texts []any
	for _, e := range h {
		texts = append(texts, field(e, "previous_text"))
	}
	if !reflect.DeepEqual(texts, []any{"v3", "v4", "v5"}) || !reflect.DeepEqual(field(h[0], "previous_tags"), []any{"tag3"}) {
		t.Fatalf("history %v", texts)
	}
}

// test_observation_history.py::TestObservationHistory::test_history_is_reclaimed_when_observations_deleted_by_type
func testHistoryIsReclaimedWhenObservationsDeletedByType(t *testing.T, a *applyEnv) {
	bankID := a.bank("test-obs-hist-type")
	obsID := a.insertObservation(bankID, "current observation", nil)
	a.appendHistory(bankID, obsID, historyEntry(1), 5)
	if _, err := banks.New(a.e).ClearMemoriesOfType(context.Background(), a.rc, bankID, "observation"); err != nil {
		t.Fatal(err)
	}
	if got := a.strings("SELECT COUNT(*)::text FROM "+a.table("observation_history")+" WHERE bank_id = $1", bankID); got[0] != "0" {
		t.Fatalf("observation_history rows leaked after typed observation delete: %v", got)
	}
}

// test_observation_history.py::TestObservationHistory::test_returns_none_for_missing_observation
func testObservationHistoryReturnsNoneForMissingObservation(t *testing.T, a *applyEnv) {
	bankID := a.bank("test-obs-hist")
	if h := a.history(bankID, ids.NewUUID().String()); h != nil {
		t.Fatalf("history %v", h)
	}
}

// test_observation_history_fk_race.py::test_append_history_for_missing_observation_is_skipped
func testAppendHistoryForMissingObservationIsSkipped(t *testing.T, a *applyEnv) {
	bankID := a.bank("test-obs-history-fk")
	text := "old"
	a.appendHistory(bankID, ids.NewUUID().String(), pg.ObservationHistorySnapshot{PreviousText: &text, PreviousTags: []string{},
		NewSourceMemoryIDs: []string{}}, 10)
}

// test_consolidation_current_tags.py::test_update_uses_current_tags_and_records_them_in_history
func testUpdateUsesCurrentTagsAndRecordsThemInHistory(t *testing.T, a *applyEnv) {
	for _, current := range [][]string{{"scope", "status:active", "knowledge:decision"}, {"scope"}, {}} {
		t.Run(pyjsonList(current), func(t *testing.T) {
			a.t = t
			ctx := context.Background()
			bankID := a.bank("test-current-tags")
			source := ids.NewUUID().String()
			a.exec("INSERT INTO "+a.table("memory_units")+" (id, bank_id, text, fact_type, tags) VALUES ($1, $2, $3, 'world', $4)",
				source, bankID, "Alice plays cello.", []string{"source:new"})
			mems := []Memory{{ID: source, Text: "Alice plays cello."}}
			snapshotTags := []string{"scope", "status:obsolete"}

			create := a.pass(bankID, nil, emptyResult())
			agg, err := core.AggregateSourceFields([]core.SourceFields{mems[0].sourceFields()}, snapshotTags)
			if err != nil {
				t.Fatal(err)
			}
			prep := &Prepared{Config: create.Config, LLM: emptyResult(), Creates: []*PreparedCreate{{Text: "Alice plays cello.",
				SourceMems: mems, SourceMemoryIDs: []string{source}, SourceFactTags: snapshotTags, Agg: agg}}}
			if _, err := create.Apply(ctx, mems, prep, nil); err != nil {
				t.Fatal(err)
			}
			obsID := a.strings("SELECT id::text FROM "+a.table("memory_units")+" WHERE bank_id = $1 AND fact_type = 'observation'", bankID)[0]
			snapshot := &recall.RetrievalResult{ID: obsID, Text: "Alice plays cello.", FactType: "observation", Tags: snapshotTags}
			a.exec("UPDATE "+a.table("memory_units")+" SET tags = $2 WHERE id = $1", obsID, current)

			update := a.pass(bankID, nil, emptyResult())
			prep = &Prepared{Config: update.Config, LLM: emptyResult(), Updates: []*PreparedUpdate{{
				Update: &core.UpdateAction{ObservationID: obsID, Text: "Alice still plays cello.", SourceFactIDs: []string{source}},
				Model:  snapshot, SourceMems: mems, SourceMemoryIDs: []string{source}, SourceFactTags: []string{"source:new"}}}}
			if _, err := update.Apply(ctx, mems, prep, nil); err != nil {
				t.Fatal(err)
			}
			text := a.strings("SELECT text FROM "+a.table("memory_units")+" WHERE id = $1", obsID)
			tagList := a.strings("SELECT unnest(tags) FROM "+a.table("memory_units")+" WHERE id = $1", obsID)
			want := append(append([]string{}, current...), "source:new")
			sort.Strings(want)
			if !reflect.DeepEqual(text, []string{"Alice still plays cello."}) || !reflect.DeepEqual(tagList, want) {
				t.Fatalf("text %v, tags %v, want %v", text, tagList, want)
			}
			h := a.history(bankID, obsID)
			got := []string{}
			for _, x := range field(h[0], "previous_tags").([]any) {
				got = append(got, x.(string))
			}
			sort.Strings(got)
			wantPrev := append([]string{}, current...)
			sort.Strings(wantPrev)
			if !reflect.DeepEqual(got, wantPrev) {
				t.Fatalf("history previous_tags %v, want %v", got, wantPrev)
			}
		})
	}
}

func pyjsonList(xs []string) string {
	s, _ := pyjson.Dumps(stringsAny(xs), pyjson.Options{})
	return s
}

// TestApplyUpstream runs the ported write-transaction tests on one database.
func TestApplyUpstream(t *testing.T) {
	a := newApplyEnv(t)
	for _, c := range []struct {
		name string
		f    func(*testing.T, *applyEnv)
	}{
		{"FailedCreateRollsBackTheDeleteItWasReplacing", testFailedCreateRollsBackTheDeleteItWasReplacing},
		{"FailedBatchDoesNotStampConsolidatedAt", testFailedBatchDoesNotStampConsolidatedAt},
		{"SuccessfulBatchCommitsObservationsAndStamps", testSuccessfulBatchCommitsObservationsAndStamps},
		{"UpdateWinsOverDeleteOfTheSameObservation", testUpdateWinsOverDeleteOfTheSameObservation},
		{"ObservationHistoryAppendReadAndCap", testObservationHistoryAppendReadAndCap},
		{"HistoryIsReclaimedWhenObservationsDeletedByType", testHistoryIsReclaimedWhenObservationsDeletedByType},
		{"ObservationHistoryReturnsNoneForMissingObservation", testObservationHistoryReturnsNoneForMissingObservation},
		{"AppendHistoryForMissingObservationIsSkipped", testAppendHistoryForMissingObservationIsSkipped},
		{"UpdateUsesCurrentTagsAndRecordsThemInHistory", testUpdateUsesCurrentTagsAndRecordsThemInHistory},
	} {
		t.Run(c.name, func(t *testing.T) {
			a.t = t
			c.f(t, a)
		})
	}
}

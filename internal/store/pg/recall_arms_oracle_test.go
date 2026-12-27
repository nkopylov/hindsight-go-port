package pg

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

const (
	armsCorpus      = "testdata/recall/queries/public.jsonl"
	armsFixtures    = "testdata/recall/fixtures/public"
	armsSnapLock    = "testdata/recall/fixtures/snapshots.lock"
	armsSeed        = 20261207
	armsMinCases    = 500
	armsScoreTol    = 1e-9
	armsDefaultRef  = "2026-03-01T09:00:00"
	armsUpdatedTime = "2026-03-01T09:00:00+00:00"
)

var armsWindows = [][2]string{
	{"2023-05-01T00:00:00+00:00", "2023-05-31T23:59:59.999999+00:00"},
	{"2023-01-01T00:00:00", "2023-12-31T23:59:59"},
	{"2026-02-01T00:00:00+02:00", "2026-03-31T00:00:00+02:00"},
	{"2000-01-01T00:00:00", "2030-01-01T00:00:00"},
	{"2026-03-01T09:00:00+00:00", "2026-03-01T09:00:00+00:00"},
	{"1900-01-01T00:00:00-05:30", "2100-12-31T23:59:59.999999-05:30"},
	{"2026-03-01T00:00:00", "2026-03-02T00:00:00"},
	{"2023-06-15T12:30:00.000001+00:00", "2023-09-01T00:00:00+00:00"},
}

// restoreSnapshot restores the HS_SNAPSHOT archive into a fresh exact-conf cluster and analyzes it.
func restoreSnapshot(t *testing.T) string {
	t.Helper()
	if u := os.Getenv("HS_SNAPSHOT_URL"); u != "" {
		return u
	}
	name := os.Getenv("HS_SNAPSHOT")
	if name == "" {
		t.Skip("HS_SNAPSHOT=<name from snapshots.lock> selects the recall snapshot")
	}
	root := dbtest.RepoRoot()
	var lock struct {
		Snapshots map[string]struct {
			File       string `json:"file"`
			DumpSHA256 string `json:"dump_sha256"`
		} `json:"snapshots"`
	}
	raw, err := os.ReadFile(filepath.Join(root, armsSnapLock))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	entry, ok := lock.Snapshots[name]
	if !ok {
		t.Fatalf("%s has no snapshot %q", armsSnapLock, name)
	}
	cache := os.Getenv("HSRUN_SNAPSHOT_DIR")
	if cache == "" {
		cache = filepath.Join(root, "runs", "cache", "snapshots")
	}
	archive := filepath.Join(cache, entry.File)
	f, err := os.Open(archive)
	if err != nil {
		t.Fatalf("%v (build it: hsrun snapshot build)", err)
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != entry.DumpSHA256 {
		t.Fatalf("%s: sha256 %s, lock %s", archive, got, entry.DumpSHA256)
	}
	bin, err := pgctl.FindBinDir()
	if err != nil {
		t.Skip(err)
	}
	port, err := pgctl.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := pgctl.Config{BinDir: bin, DataDir: filepath.Join(dir, "data"), Port: port, LogPath: filepath.Join(dir, "postgres.log"),
		ConfFile: filepath.Join(root, "harness", "pg", "postgresql.exact.conf")}
	ctx := context.Background()
	if err := pgctl.Initdb(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	srv, err := pgctl.Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_restore"), "--no-owner", "--no-privileges", "--exit-on-error",
		"-d", srv.DatabaseURL(), archive)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pg_restore: %v\n%s", err, out)
	}
	conn, err := pgx.Connect(ctx, srv.DatabaseURL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
	return srv.DatabaseURL()
}

type corpusRow struct {
	ID           string  `json:"id"`
	Bank         string  `json:"bank"`
	ExpectStatus int     `json:"expect_status"`
	EmbedText    *string `json:"embed_text"`
	Body         string  `json:"body"`
}

type corpusBody struct {
	Types          *[]string        `json:"types"`
	Budget         *string          `json:"budget"`
	Tags           []string         `json:"tags"`
	TagsMatch      *string          `json:"tags_match"`
	TagGroups      json.RawMessage  `json:"tag_groups"`
	QueryTimestamp *string          `json:"query_timestamp"`
	TemporalWindow *json.RawMessage `json:"temporal_window"`
	MinScores      *struct {
		Semantic *float64 `json:"semantic"`
		Keyword  *float64 `json:"keyword"`
	} `json:"min_scores"`
}

// queryEmbeddings maps sha256(text) to the recorded vector as the str(list) text recall binds.
func queryEmbeddings(t *testing.T, root string) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, armsFixtures, "*", "emb", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var rec struct {
			TextSHA256 string `json:"text_sha256"`
			Embedding  string `json:"embedding"`
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		b, err := base64.StdEncoding.DecodeString(rec.Embedding)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		v := make([]float64, len(b)/4)
		for i := range v {
			v[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:])))
		}
		out[rec.TextSHA256] = pyfmt.ReprFloatList(v)
	}
	return out
}

type armsCase struct {
	ID   string
	Env  map[string]string
	Args map[string]any
}

func hasFuzzy(raw json.RawMessage) bool { return strings.Contains(string(raw), `"fuzzy"`) }

// armsCases derives recall_unified inputs from the public corpus: the row's bank, embedded text,
// types, budget, tags and min_scores, plus seeded text-search/graph switches, updated_at bounds,
// config overrides and a temporal window (the row's, the analyzer's or a fixed one).
func armsCases(t *testing.T, root string, max int) []armsCase {
	t.Helper()
	emb := queryEmbeddings(t, root)
	f, err := os.Open(filepath.Join(root, armsCorpus))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r := rand.New(rand.NewPCG(armsSeed, armsSeed))
	budgets := map[string]int{"low": 100, "mid": 300, "high": 1000}
	var out []armsCase
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() && len(out) < max {
		var row corpusRow
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		if row.ExpectStatus != 200 || row.EmbedText == nil {
			continue
		}
		sum := sha256.Sum256([]byte(*row.EmbedText))
		vec, ok := emb[hex.EncodeToString(sum[:])]
		if !ok {
			t.Fatalf("%s: no recorded embedding", row.ID)
		}
		var body corpusBody
		if err := json.Unmarshal([]byte(row.Body), &body); err != nil {
			t.Fatalf("%s: %v", row.ID, err)
		}
		factTypes := recall.DefaultFactTypes
		if body.Types != nil {
			factTypes = slices.DeleteFunc(slices.Clone(*body.Types), func(s string) bool { return s == "opinion" })
		}
		if len(factTypes) == 0 {
			continue
		}
		limit := 300
		if body.Budget != nil {
			limit = budgets[*body.Budget]
		}
		i := len(out)
		args := map[string]any{
			"bank_id":            row.Bank,
			"fact_types":         factTypes,
			"query_text":         *row.EmbedText,
			"query_embedding":    vec,
			"limit":              limit,
			"tags":               body.Tags,
			"tags_match":         "any",
			"enable_text_search": r.IntN(5) < 3,
			"enable_graph":       r.IntN(5) < 4,
			"graph":              "link_expansion",
		}
		if body.TagsMatch != nil {
			args["tags_match"] = *body.TagsMatch
		}
		if len(body.TagGroups) > 0 && string(body.TagGroups) != "null" && !hasFuzzy(body.TagGroups) {
			args["tag_groups"] = body.TagGroups
		}
		if body.MinScores != nil {
			args["min_semantic"] = body.MinScores.Semantic
			args["min_keyword"] = body.MinScores.Keyword
		}
		switch r.IntN(10) {
		case 0:
			args["created_after"] = "2020-01-01T00:00:00+00:00"
		case 1:
			args["created_before"] = armsUpdatedTime
		case 2:
			args["created_after"], args["created_before"] = "2020-01-01T00:00:00", "2030-01-01T00:00:00+00:00"
		}
		switch {
		case body.TemporalWindow != nil && string(*body.TemporalWindow) != "null":
			var w struct{ Start, End string }
			if err := json.Unmarshal(*body.TemporalWindow, &w); err != nil {
				t.Fatalf("%s: %v", row.ID, err)
			}
			args["window"] = []string{w.Start, w.End}
		case i%4 == 1:
			ref := armsDefaultRef
			if body.QueryTimestamp != nil {
				ref = *body.QueryTimestamp
			}
			args["window"] = map[string]string{"analyze": ref}
		case i%4 >= 2:
			w := armsWindows[r.IntN(len(armsWindows))]
			args["window"] = []string{w[0], w[1]}
		}
		env := map[string]string{}
		switch r.IntN(12) {
		case 0:
			env["HINDSIGHT_API_BM25_MAX_QUERY_TERMS"] = "4"
		case 1:
			env["HINDSIGHT_API_SEMANTIC_MIN_SIMILARITY"] = "0.1"
		case 2:
			env["HINDSIGHT_API_TEMPORAL_SEMANTIC_MIN_SIMILARITY"] = "0.25"
		case 3:
			env["HINDSIGHT_API_BM25_MIN_SCORE"] = "0.05"
		case 4:
			env["HINDSIGHT_API_GRAPH_SEED_MIN_SIMILARITY"] = "0.2"
		case 5:
			env["HINDSIGHT_API_BM25_MAX_QUERY_TERMS"] = "2"
			env["HINDSIGHT_API_BM25_SELECTIVE_TERMS"] = "false"
		case 6:
			env["HINDSIGHT_API_SEMANTIC_MIN_SIMILARITY"] = "0.0"
			env["HINDSIGHT_API_TEMPORAL_SEMANTIC_MIN_SIMILARITY"] = "0.0"
		}
		out = append(out, armsCase{ID: fmt.Sprintf("%04d-%s", i, row.ID), Env: env, Args: args})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type graphCall struct {
	FactType string   `json:"fact_type"`
	Seeds    []string `json:"seeds"`
}

type recordingGraph struct {
	inner recall.GraphRetriever
	mu    sync.Mutex
	calls []graphCall
}

func (g *recordingGraph) Retrieve(ctx context.Context, conns recall.Conns, q recall.GraphQuery) ([]*recall.RetrievalResult, error) {
	call := graphCall{FactType: q.FactType}
	if q.SeedsPreselected {
		call.Seeds = make([]string, len(q.Seeds))
		for i, s := range q.Seeds {
			call.Seeds[i] = s.ID
		}
	}
	g.mu.Lock()
	g.calls = append(g.calls, call)
	g.mu.Unlock()
	if g.inner == nil {
		return nil, nil
	}
	return g.inner.Retrieve(ctx, conns, q)
}

func f64Arg(p *float64) any {
	if p == nil {
		return nil
	}
	return map[string]string{"f64": fmt.Sprintf("%016x", math.Float64bits(*p))}
}

func isoArg(p *time.Time) any {
	if p == nil {
		return nil
	}
	return pyfmt.Isoformat(*p)
}

// armsResult is a RetrievalResult in the oracle's encoding.
func armsResult(t *testing.T, r *recall.RetrievalResult) map[string]any {
	var meta any
	if r.Metadata != nil {
		s, err := pyjson.Dumps(r.Metadata, pyjson.Options{EnsureASCII: true})
		if err != nil {
			t.Fatal(err)
		}
		meta = s
	}
	var proof any
	if r.ProofCount != nil {
		proof = *r.ProofCount
	}
	var tagList any
	if r.Tags != nil {
		tagList = r.Tags
	}
	str := func(p *string) any {
		if p == nil {
			return nil
		}
		return *p
	}
	return map[string]any{
		"id": r.ID, "text": r.Text, "fact_type": r.FactType, "context": str(r.Context),
		"event_date": isoArg(r.EventDate), "occurred_start": isoArg(r.OccurredStart), "occurred_end": isoArg(r.OccurredEnd),
		"mentioned_at": isoArg(r.MentionedAt), "document_id": str(r.DocumentID), "chunk_id": str(r.ChunkID),
		"tags": tagList, "metadata": meta, "proof_count": proof,
		"similarity": f64Arg(r.Similarity), "bm25_score": f64Arg(r.BM25Score), "activation": f64Arg(r.Activation),
		"temporal_score": f64Arg(r.TemporalScore), "temporal_proximity": f64Arg(r.TemporalProximity),
	}
}

func armsList(t *testing.T, rs []*recall.RetrievalResult) []any {
	out := make([]any, len(rs))
	for i, r := range rs {
		out[i] = armsResult(t, r)
	}
	return out
}

type armsAnswer struct {
	Window   []string                              `json:"window"`
	ByType   map[string]map[string]json.RawMessage `json:"by_type"`
	Graph    []graphCall                           `json:"graph_calls"`
	Combined map[string]json.RawMessage            `json:"combined"`
	GraphSQL []json.RawMessage                     `json:"graph_sql"`
}

type armsRun struct {
	c      armsCase
	py     armsAnswer
	goTyp  map[string]*recall.Arms
	goComb recall.CombinedArms
	goGrph []graphCall
	goSQL  []string
	err    error
	// parallel asks for the parallel arms, with the window handed over late.
	parallel bool
}

func armsWindow(t *testing.T, w []string) *temporal.Window {
	if w == nil {
		return nil
	}
	parse := func(s string) time.Time {
		d, err := pyiso.FromISOFormat(s)
		if err != nil {
			t.Fatal(err)
		}
		return d.Time()
	}
	return &temporal.Window{Start: parse(w[0]), End: parse(w[1])}
}

func optTimeArg(t *testing.T, v any) *time.Time {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	d, err := pyiso.FromISOFormat(s)
	if err != nil {
		t.Fatal(err)
	}
	tm := d.Time()
	return &tm
}

func runGoArms(t *testing.T, s *Store, p *pool.Pool, run *armsRun, log *graphSQLLog) {
	a := run.c.Args
	var env []string
	for k, v := range run.c.Env {
		env = append(env, k+"="+v)
	}
	cfg, err := config.Parse(env)
	if err != nil {
		t.Fatal(err)
	}
	st := &cfg.Static
	var groups []tags.Group
	if raw, ok := a["tag_groups"].(json.RawMessage); ok {
		v, err := pyjson.Loads(raw)
		if err != nil {
			t.Fatal(err)
		}
		if groups, err = tags.ParseGroups(v); err != nil {
			t.Fatal(err)
		}
	}
	tagList, _ := a["tags"].([]string)
	q := recall.UnifiedQuery{
		BankID:                    a["bank_id"].(string),
		FactTypes:                 a["fact_types"].([]string),
		QueryEmbedding:            a["query_embedding"].(string),
		QueryText:                 a["query_text"].(string),
		Limit:                     a["limit"].(int),
		TemporalWindow:            armsWindow(t, run.py.Window),
		TemporalSemanticThreshold: st.TemporalSemanticMinSimilarity,
		Filter: recall.Filter{
			Tags: tagList, TagsMatch: tags.Match(a["tags_match"].(string)), TagGroups: groups,
			CreatedAfter: optTimeArg(t, a["created_after"]), CreatedBefore: optTimeArg(t, a["created_before"]),
		},
		EnableTextSearch: a["enable_text_search"].(bool),
		EnableGraph:      a["enable_graph"].(bool),
	}
	if v, ok := a["min_semantic"].(*float64); ok {
		q.MinSemantic = v
	}
	if v, ok := a["min_keyword"].(*float64); ok {
		q.MinKeyword = v
	}
	if run.parallel {
		window := q.TemporalWindow
		q.Parallel, q.TemporalWindow, q.LateWindow = true, nil, func() *temporal.Window { return window }
	}
	graph := &recordingGraph{}
	if a["graph"] == "link_expansion" {
		le := NewLinkExpansion(s, st)
		if a["graph_timeout"] == true {
			le.forceTimeout = func() bool { return true }
		}
		graph.inner = le
	}
	run.goTyp, run.err = s.RecallUnified(context.Background(), recall.NewBudgetedPool(p, recall.DefaultConnectionBudget), st, q, graph)
	if run.err == nil {
		run.goComb = recall.CombineArms(q.FactTypes, run.goTyp)
	}
	run.goGrph = graph.calls
	if log != nil {
		run.goSQL = log.take()
	}
}

var (
	armsOnce sync.Once
	armsRuns []*armsRun
)

func armsOracleRuns(t *testing.T) []*armsRun {
	armsOnce.Do(func() {
		if os.Getenv("HS_ORACLE") != "1" {
			return
		}
		url := restoreSnapshot(t)
		armsURL = url
		permURL := ""
		if os.Getenv("HS_SNAPSHOT_URL") == "" {
			permURL = permutedCopy(t, url)
		}
		root := dbtest.RepoRoot()
		max := 1400
		if os.Getenv("HS_ORACLE_CASES") != "" {
			max = recallOracleCases(t)
		}
		cases := armsCases(t, root, max)
		if only := os.Getenv("HS_ARMS_ONLY"); only != "" {
			cases = slices.DeleteFunc(cases, func(c armsCase) bool { return !strings.HasPrefix(c.ID, only) })
			raw, _ := json.Marshal(cases)
			t.Logf("case: %s", raw)
		}
		orc := oracletest.Pool(t, oracle.Options{Procs: 4, Timeout: 10 * time.Minute})
		runPython := func(cases []armsCase) []armsAnswer {
			calls := make([]oracle.BatchCall, len(cases))
			for i, c := range cases {
				args := map[string]any{"dsn": url, "env": c.Env}
				for k, v := range c.Args {
					args[k] = v
				}
				calls[i] = oracle.BatchCall{Fn: "recall.arms", Args: args}
			}
			res, err := orc.CallMany(context.Background(), calls, 10)
			if err != nil {
				t.Fatalf("oracle: %v", err)
			}
			out := make([]armsAnswer, len(cases))
			for i, c := range cases {
				if res[i].Err != nil {
					t.Fatalf("%s: python: %v", c.ID, res[i].Err)
				}
				if err := json.Unmarshal(res[i].Raw, &out[i]); err != nil {
					t.Fatalf("%s: %v", c.ID, err)
				}
			}
			return out
		}
		answers := runPython(cases)
		log := &graphSQLLog{}
		p := openArmsPool(t, url, log)
		defer p.Close()
		s := New(fq.Names{Configured: "public"})
		for i, c := range cases {
			run := &armsRun{c: c, py: answers[i]}
			runGoArms(t, s, p, run, log)
			armsRuns = append(armsRuns, run)
		}
		graphExtraRuns(t, s, permURL, runPython, cases)
	})
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	if len(armsRuns) == 0 {
		t.Skip("no cases (snapshot or oracle setup failed in the first subtest)")
	}
	return armsRuns
}

// sameResults compares two encoded result lists: ids in order exactly, scores within armsScoreTol
// (exact matches counted), every other field exactly.
func sameResults(want, got any, exact, approx *int) string {
	w, _ := want.([]any)
	g, _ := got.([]any)
	if (want == nil) != (got == nil) || len(w) != len(g) {
		return fmt.Sprintf("length python %d, go %d", len(w), len(g))
	}
	for i := range w {
		wm, gm := w[i].(map[string]any), g[i].(map[string]any)
		if wm["id"] != gm["id"] {
			return fmt.Sprintf("position %d: python %v %v, go %v %v", i, wm["id"], scoreDebug(wm), gm["id"], scoreDebug(gm))
		}
		for k, wv := range wm {
			gv := gm[k]
			wf, wok := wv.(map[string]any)
			gf, gok := gv.(map[string]any)
			if wok && gok {
				if wf["f64"] == gf["f64"] {
					*exact++
					continue
				}
				x, y := hexFloat(wf["f64"]), hexFloat(gf["f64"])
				if math.Abs(x-y) <= armsScoreTol {
					*approx++
					continue
				}
				return fmt.Sprintf("position %d (%v) %s: python %v, go %v", i, wm["id"], k, x, y)
			}
			wj, _ := json.Marshal(wv)
			gj, _ := json.Marshal(gv)
			if string(wj) != string(gj) {
				return fmt.Sprintf("position %d (%v) %s: python %s, go %s", i, wm["id"], k, wj, gj)
			}
		}
	}
	return ""
}

// graphCallsKey orders the graph calls by fact type: the Go arms run concurrently.
func graphCallsKey(calls []graphCall) string {
	keys := make([]string, len(calls))
	for i, c := range calls {
		seeds := "None"
		if c.Seeds != nil {
			seeds = "[" + strings.Join(c.Seeds, ",") + "]"
		}
		keys[i] = c.FactType + ":" + seeds
	}
	slices.Sort(keys)
	return strings.Join(keys, " ")
}

func scoreDebug(m map[string]any) string {
	var parts []string
	for _, k := range []string{"similarity", "bm25_score", "temporal_score", "temporal_proximity"} {
		if f, ok := m[k].(map[string]any); ok {
			parts = append(parts, fmt.Sprintf("%s=%v", k, hexFloat(f["f64"])))
		}
	}
	return strings.Join(parts, ",")
}

func hexFloat(v any) float64 {
	s, _ := v.(string)
	var bits uint64
	_, _ = fmt.Sscanf(s, "%x", &bits)
	return math.Float64frombits(bits)
}

func roundTrip(t *testing.T, v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func decodeRaw(t *testing.T, raw json.RawMessage) any {
	var out any
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func armsOfType(a *recall.Arms, arm string) []*recall.RetrievalResult {
	if a == nil {
		return nil
	}
	switch arm {
	case "semantic":
		return a.Semantic
	case "bm25":
		return a.BM25
	case "graph":
		return a.Graph
	}
	return a.Temporal
}

func combinedArm(c recall.CombinedArms, arm string) []*recall.RetrievalResult {
	switch arm {
	case "semantic":
		return c.Semantic
	case "bm25":
		return c.BM25
	case "graph":
		return c.Graph
	}
	return c.Temporal
}

func TestArmsOracle(t *testing.T) {
	for _, arm := range []string{"semantic", "bm25", "temporal", "graph"} {
		t.Run(arm, func(t *testing.T) {
			runs := armsOracleRuns(t)
			var cases, nonEmpty, rows, exact, approx, mismatches, stmts, seedStmts int
			fail := func(id, format string, a ...any) {
				mismatches++
				if mismatches <= 20 {
					t.Errorf("%s: "+format, append([]any{id}, a...)...)
				}
			}
			for _, run := range runs {
				id := run.c.ID
				if run.err != nil {
					fail(id, "go: %v", run.err)
					continue
				}
				switch arm {
				case "bm25":
					if !run.c.Args["enable_text_search"].(bool) {
						continue
					}
				case "temporal":
					if run.py.Window == nil {
						continue
					}
				case "graph":
					if !run.c.Args["enable_graph"].(bool) {
						continue
					}
					stmts += len(run.goSQL)
					for _, st := range run.goSQL {
						if strings.Contains(st, "AND fact_type = $3") {
							seedStmts++
						}
					}
					if msg := sqlDiff(pyGraphSQL(t, run.py.GraphSQL), run.goSQL); msg != "" {
						fail(id, "graph statements: %s", msg)
					}
				}
				cases++
				types := slices.Sorted(func(yield func(string) bool) {
					for ft := range run.py.ByType {
						if !yield(ft) {
							return
						}
					}
				})
				if len(types) != len(run.goTyp) {
					fail(id, "fact types python %v, go %d", types, len(run.goTyp))
					continue
				}
				hit := false
				for _, ft := range types {
					want := decodeRaw(t, run.py.ByType[ft][arm])
					goList := armsOfType(run.goTyp[ft], arm)
					got := roundTrip(t, armsList(t, goList))
					if want == nil {
						want = []any{}
					}
					if msg := sameResults(want, got, &exact, &approx); msg != "" {
						fail(id, "%s %s: %s", ft, arm, msg)
					}
					rows += len(goList)
					hit = hit || len(goList) > 0
				}
				if hit {
					nonEmpty++
				}
				wantComb := decodeRaw(t, run.py.Combined[arm])
				var gotComb any
				if l := combinedArm(run.goComb, arm); l != nil || arm != "temporal" {
					gotComb = roundTrip(t, armsList(t, l))
				}
				if msg := sameResults(wantComb, gotComb, &exact, &approx); msg != "" {
					fail(id, "combined %s: %s", arm, msg)
				}
				if arm == "semantic" {
					want := run.py.Graph
					if !run.c.Args["enable_graph"].(bool) {
						want = nil
					}
					if w, g := graphCallsKey(want), graphCallsKey(run.goGrph); w != g {
						fail(id, "graph seeds python %s, go %s", w, g)
					}
				}
			}
			t.Logf("%s: %d cases, %d with rows, %d rows, %d scores exact, %d within %g, %d mismatches",
				arm, cases, nonEmpty, rows, exact, approx, armsScoreTol, mismatches)
			if arm == "graph" {
				t.Logf("graph: %d statements equal in text and arguments, %d of them the arm's own seed search", stmts, seedStmts)
			}
			if cases < armsMinCases && os.Getenv("HS_ORACLE_CASES") == "" {
				t.Errorf("%d %s cases, want >= %d", cases, arm, armsMinCases)
			}
		})
	}
}

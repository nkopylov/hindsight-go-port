package recall_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const (
	consProfile  = "recall-E1"
	consPerKind  = 120
	consMinKind  = 100
	consScoreTol = 1e-9
	consNow      = "2026-03-01T09:00:00"
)

// consSettings are the consolidation recall settings the plan names: the reference defaults,
// which recall-E1 does not override.
var consSettings = pipeline.ConsolidationSettings{RecallBudget: "low", MaxTokens: 512, SourceFactsMaxTokens: 4096,
	SourceFactsMaxTokensPerObservation: 256}

// consKwargs are the keyword arguments of consolidation's recall call, in source order, with the
// literal values ConsolidationRequest must carry ("" for a value taken from the call's inputs).
var consKwargs = [][2]string{
	{"bank_id", ""}, {"query", ""}, {"budget", ""}, {"max_tokens", ""}, {"fact_type", "['observation']"},
	{"request_context", ""}, {"tags", ""}, {"tags_match", ""}, {"include_source_facts", "True"},
	{"max_source_facts_tokens", ""}, {"max_source_facts_tokens_per_observation", ""},
	{"reranking", "'interleave'"}, {"_connection_budget", "1"}, {"_quiet", "True"}, {"_query_embedding", ""},
}

func TestOracleConsolidationCall(t *testing.T) {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	orc := oracletest.Pool(t, oracle.Options{Procs: 1})
	var got []struct{ Name, Value string }
	if err := orc.CallInto(context.Background(), "recall.consolidation_call", map[string]any{}, &got); err != nil {
		t.Fatal(err)
	}
	checkConsolidationCall(t, got)
}

func checkConsolidationCall(t *testing.T, got []struct{ Name, Value string }) {
	t.Helper()
	if len(got) != len(consKwargs) {
		t.Fatalf("consolidator.py passes %d keyword arguments, want %d: %+v", len(got), len(consKwargs), got)
	}
	for i, kw := range consKwargs {
		if got[i].Name != kw[0] || (kw[1] != "" && got[i].Value != kw[1]) {
			t.Errorf("argument %d: %s=%s, want %s=%s", i, got[i].Name, got[i].Value, kw[0], kw[1])
		}
	}
	r := pipeline.ConsolidationRequest(&engine.RequestContext{Internal: true}, "b", "q", nil, pipeline.ConsolidationSettings{}, nil)
	if !slices.Equal(r.FactTypes, []string{"observation"}) || !r.IncludeSourceFacts || r.Reranking != pipeline.Interleave ||
		r.ConnectionBudget == nil || *r.ConnectionBudget != 1 || !r.Quiet || r.IncludeEntities || r.IncludeChunks ||
		r.PreferObservations == nil || *r.PreferObservations {
		t.Errorf("ConsolidationRequest: %+v", r)
	}
	if r.TagsMatch != tags.Any {
		t.Errorf("no tags: tags_match %v, want any", r.TagsMatch)
	}
	if r := pipeline.ConsolidationRequest(nil, "b", "q", []string{"x"}, pipeline.ConsolidationSettings{}, nil); r.TagsMatch != tags.AllStrict {
		t.Errorf("tags: tags_match %v, want all_strict", r.TagsMatch)
	}
}

// restoreRecallSnapshot restores the HS_SNAPSHOT archive into a fresh exact-conf cluster.
func restoreRecallSnapshot(t *testing.T) string {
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
	raw, err := os.ReadFile(filepath.Join(root, "testdata/recall/fixtures/snapshots.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	entry, ok := lock.Snapshots[name]
	if !ok {
		t.Fatalf("snapshots.lock has no snapshot %q", name)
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

// consolidationEnv is the profile's HINDSIGHT_API_* settings over dsn.
func consolidationEnv(t *testing.T, dsn string) map[string]string {
	t.Helper()
	p, err := proc.LoadProfile(filepath.Join(dbtest.RepoRoot(), "harness", "profiles"), consProfile)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := p.Expand(map[string]string{"HSRUN_PORT": "0", "HSRUN_DATABASE_URL": dsn, "HSRUN_PROXY_URL": "http://127.0.0.1:9",
		"HSRUN_FLASHRANK_CACHE": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, e := range kv {
		k, v, _ := strings.Cut(e, "=")
		if strings.HasPrefix(k, "HINDSIGHT_API_") {
			env[k] = v
		}
	}
	return env
}

type consCase struct {
	FactID, Bank, Query, Embedding string
	Tags                           []string
}

// consolidationCases are built from the snapshot's embedded memory units in md5(id) order.
// Untagged: consPerKind world/experience facts of banks with observations, each in its own bank.
// Tagged: every tagged world/experience fact of a bank with observations, with its own tags; the
// snapshot has too few of them, so each distinct (bank, tags) of a tagged unit in such a bank is
// also a scope that takes the text and vector of units of its own bank first, then of the
// others, until about consPerKind tagged cases in all. own counts the first kind.
func consolidationCases(t *testing.T, ctx context.Context, dsn string) (cases []consCase, own int) {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	const q = `SELECT mu.id::text, mu.bank_id, mu.text, mu.embedding::text, COALESCE(mu.tags, '{}'),
  mu.fact_type IN ('world', 'experience'),
  EXISTS (SELECT 1 FROM public.memory_units o WHERE o.bank_id = mu.bank_id AND o.fact_type = 'observation')
FROM public.memory_units mu
WHERE mu.embedding IS NOT NULL
ORDER BY md5(mu.id::text)`
	rows, err := conn.Query(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	var units, scopes, untagged, owned []consCase
	seen := map[string]bool{}
	for rows.Next() {
		var c consCase
		var raw, hasObs bool
		if err := rows.Scan(&c.FactID, &c.Bank, &c.Query, &c.Embedding, &c.Tags, &raw, &hasObs); err != nil {
			t.Fatal(err)
		}
		units = append(units, c)
		key := c.Bank + "\x00" + strings.Join(c.Tags, "\x00")
		if len(c.Tags) > 0 && raw && hasObs {
			owned = append(owned, c)
		}
		switch {
		case len(c.Tags) > 0 && hasObs && !seen[key]:
			seen[key] = true
			scopes = append(scopes, c)
		case len(c.Tags) == 0 && raw && hasObs && len(untagged) < consPerKind:
			untagged = append(untagged, c)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(scopes) == 0 || len(untagged) < consMinKind {
		t.Fatalf("%d tag scopes, %d untagged facts in banks with observations", len(scopes), len(untagged))
	}
	tagged := slices.Clone(owned)
	per := (consPerKind + len(scopes) - 1) / len(scopes)
	for i, s := range scopes {
		donors := slices.Clone(units)
		slices.SortStableFunc(donors, func(a, b consCase) int {
			switch {
			case a.Bank == s.Bank && b.Bank != s.Bank:
				return -1
			case a.Bank != s.Bank && b.Bank == s.Bank:
				return 1
			}
			return 0
		})
		if !slices.ContainsFunc(owned, func(o consCase) bool { return o.FactID == s.FactID }) {
			tagged = append(tagged, s)
		}
		for k, n := 0, 0; n < per-1 && k < len(donors); k++ {
			f := donors[k]
			if f.Bank != s.Bank {
				f = donors[(i*per+k)%len(donors)]
			}
			if f.FactID == s.FactID {
				continue
			}
			tagged = append(tagged, consCase{FactID: f.FactID + "@" + s.FactID, Bank: s.Bank, Query: f.Query,
				Embedding: f.Embedding, Tags: s.Tags})
			n++
		}
	}
	return append(tagged, untagged...), len(owned)
}

type pyFact struct {
	ID            string                     `json:"id"`
	Text          string                     `json:"text"`
	FactType      string                     `json:"fact_type"`
	DocumentID    *string                    `json:"document_id"`
	ChunkID       *string                    `json:"chunk_id"`
	Tags          []string                   `json:"tags"`
	SourceFactIDs []string                   `json:"source_fact_ids"`
	Entities      []string                   `json:"entities"`
	RawScores     map[string]json.RawMessage `json:"scores"`
}

type pyConsAnswer struct {
	Window   []string `json:"window"`
	Settings struct {
		RecallBudget                       string `json:"recall_budget"`
		MaxTokens                          int    `json:"max_tokens"`
		SourceFactsMaxTokens               int    `json:"source_facts_max_tokens"`
		SourceFactsMaxTokensPerObservation int    `json:"source_facts_max_tokens_per_observation"`
	} `json:"settings"`
	Results              []pyFact            `json:"results"`
	SourceFacts          [][]json.RawMessage `json:"source_facts"`
	SourceFactsTruncated *bool               `json:"source_facts_truncated"`
}

func pyTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	t, _ := time.ParseInLocation("2006-01-02T15:04:05.999999999", s, time.UTC)
	return t
}

func pyScore(raw json.RawMessage) (*float64, error) {
	if raw == nil || string(raw) == "null" {
		return nil, nil
	}
	var b struct{ F64 string }
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	u, err := strconv.ParseUint(b.F64, 16, 64)
	if err != nil {
		return nil, err
	}
	f := math.Float64frombits(u)
	return &f, nil
}

func scoreDiff(name string, want json.RawMessage, got *float64) string {
	w, err := pyScore(want)
	if err != nil {
		return fmt.Sprintf("%s: %v", name, err)
	}
	switch {
	case w == nil && got == nil:
		return ""
	case w == nil || got == nil:
		return fmt.Sprintf("%s: python %v go %v", name, w, got)
	case math.Abs(*w-*got) > consScoreTol:
		return fmt.Sprintf("%s: python %v go %v", name, *w, *got)
	}
	return ""
}

func eqPtr(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func diffConsolidation(want *pyConsAnswer, got *pipeline.Result) []string {
	var d []string
	wantIDs := make([]string, len(want.Results))
	for i, f := range want.Results {
		wantIDs[i] = f.ID
	}
	gotIDs := make([]string, len(got.Facts))
	for i, f := range got.Facts {
		gotIDs[i] = f.ID
	}
	if !slices.Equal(wantIDs, gotIDs) {
		return []string{fmt.Sprintf("results: python %v go %v", wantIDs, gotIDs)}
	}
	for i, w := range want.Results {
		g := got.Facts[i]
		if w.Text != g.Text || w.FactType != g.FactType || !slices.Equal(w.Tags, g.Tags) ||
			!eqPtr(w.DocumentID, g.DocumentID) || !eqPtr(w.ChunkID, g.ChunkID) {
			d = append(d, fmt.Sprintf("%s: fields differ", w.ID))
		}
		if !slices.Equal(w.SourceFactIDs, g.SourceFactIDs) || (w.SourceFactIDs == nil) != (g.SourceFactIDs == nil) {
			d = append(d, fmt.Sprintf("%s: source_fact_ids python %v go %v", w.ID, w.SourceFactIDs, g.SourceFactIDs))
		}
		if w.Entities != nil || g.Entities != nil {
			d = append(d, fmt.Sprintf("%s: entities python %v go %v", w.ID, w.Entities, g.Entities))
		}
		final := g.Scores.Final
		for _, s := range []struct {
			name string
			v    *float64
		}{{"final", &final}, {"reranker", g.Scores.Reranker}, {"semantic", g.Scores.Semantic}, {"keyword", g.Scores.Keyword}} {
			if m := scoreDiff(w.ID+" "+s.name, w.RawScores[s.name], s.v); m != "" {
				d = append(d, m)
			}
		}
	}
	if (want.SourceFacts == nil) != (got.SourceFacts == nil) || len(want.SourceFacts) != len(got.SourceFacts) {
		return append(d, fmt.Sprintf("source_facts: python %d go %d", len(want.SourceFacts), len(got.SourceFacts)))
	}
	for i, pair := range want.SourceFacts {
		var id string
		var f pyFact
		if len(pair) != 2 || json.Unmarshal(pair[0], &id) != nil || json.Unmarshal(pair[1], &f) != nil {
			return append(d, fmt.Sprintf("source_facts[%d]: bad oracle entry", i))
		}
		g := got.SourceFacts[i]
		if id != g.ID || f.ID != g.ID || f.Text != g.Text || f.FactType != g.FactType || !slices.Equal(f.Tags, g.Tags) ||
			!eqPtr(f.DocumentID, g.DocumentID) || !eqPtr(f.ChunkID, g.ChunkID) {
			d = append(d, fmt.Sprintf("source_facts[%d]: python %s go %s", i, id, g.ID))
		}
		if f.RawScores != nil {
			d = append(d, fmt.Sprintf("source_facts[%d]: python scores %s", i, f.RawScores))
		}
	}
	wantTrunc := want.SourceFactsTruncated != nil && *want.SourceFactsTruncated
	if want.SourceFactsTruncated == nil || wantTrunc != got.SourceFactsTruncated {
		d = append(d, fmt.Sprintf("source_facts_truncated: python %v go %v", want.SourceFactsTruncated, got.SourceFactsTruncated))
	}
	return d
}

func intValue(v any) int {
	n, _ := v.(int64)
	return int(n)
}

func TestOracleConsolidationRecall(t *testing.T) {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	dsn := restoreRecallSnapshot(t)
	ctx := context.Background()
	orc := oracletest.Pool(t, oracle.Options{Procs: 1, Timeout: 20 * time.Minute})
	var call []struct{ Name, Value string }
	if err := orc.CallInto(ctx, "recall.consolidation_call", map[string]any{}, &call); err != nil {
		t.Fatal(err)
	}
	checkConsolidationCall(t, call)

	env := consolidationEnv(t, dsn)
	var environ []string
	for k, v := range env {
		environ = append(environ, k+"="+v)
	}
	slices.Sort(environ)
	cfg, err := config.Parse(environ)
	if err != nil {
		t.Fatal(err)
	}
	st := &cfg.Static
	pl, err := pool.Open(ctx, pool.Options{URL: dsn, MinSize: 1, MaxSize: 8})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pl.Close)
	now, _ := time.ParseInLocation("2006-01-02T15:04:05", consNow, time.UTC)
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clock.NewFixed(now))
	ce, err := rerank.FromConfig(st, cfg.Bank.EnableReranking)
	if err != nil {
		t.Fatal(err)
	}
	langs := []string{"en", "ru", "de"}
	if st.QueryAnalyzerLanguages != nil {
		langs = *st.QueryAnalyzerLanguages
	}
	an, err := temporal.NewAnalyzer(langs, dateparse.Searcher{})
	if err != nil {
		t.Fatal(err)
	}
	enc, err := tokenizer.Get(st.TokenizerEncoding)
	if err != nil {
		t.Fatal(err)
	}
	store := pg.New(e.Names)
	svc := pipeline.New(pipeline.Deps{
		Static: st, Clock: e.Clock, Authenticate: e.Authenticate, Banks: banks.New(e),
		BankConfig: func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
			return e.Resolver.BankConfig(ctx, bankID, true)
		},
		Pool: pl, Memories: store, Graph: pg.NewLinkExpansion(store, st),
		EmbedQuery: func(context.Context, string) ([]float64, error) {
			return nil, fmt.Errorf("consolidation recalls pass the query vector")
		},
		Analyzer: an, Reranker: ce, Encoding: enc, Enrich: store,
	})

	cases, own := consolidationCases(t, ctx, dsn)
	byBank := map[string][]int{}
	var bankOrder []string
	for i, c := range cases {
		if _, ok := byBank[c.Bank]; !ok {
			bankOrder = append(bankOrder, c.Bank)
		}
		byBank[c.Bank] = append(byBank[c.Bank], i)
	}
	answers := make([]pyConsAnswer, len(cases))
	for _, bank := range bankOrder {
		var args []map[string]any
		for _, i := range byBank[bank] {
			args = append(args, map[string]any{"query": cases[i].Query, "embedding": cases[i].Embedding, "tags": cases[i].Tags})
		}
		var got []pyConsAnswer
		if err := orc.CallInto(ctx, "recall.consolidation_recall",
			map[string]any{"dsn": dsn, "env": env, "now": consNow, "bank_id": bank, "cases": args}, &got); err != nil {
			t.Fatalf("bank %s: %v", bank, err)
		}
		for j, i := range byBank[bank] {
			answers[i] = got[j]
		}
	}

	var windowDeviations, nonEmpty, nonEmptyTagged, withSources, truncated int
	for i, c := range cases {
		want := &answers[i]
		res, err := e.Resolver.Resolve(ctx, c.Bank, false)
		if err != nil {
			t.Fatal(err)
		}
		s := pipeline.ConsolidationSettings{
			RecallBudget:                       st.ConsolidationRecallBudget,
			MaxTokens:                          st.ConsolidationMaxTokens,
			SourceFactsMaxTokens:               intValue(res.Get("consolidation_source_facts_max_tokens")),
			SourceFactsMaxTokensPerObservation: intValue(res.Get("consolidation_source_facts_max_tokens_per_observation")),
		}
		ws := want.Settings
		if s.RecallBudget != ws.RecallBudget || s.MaxTokens != ws.MaxTokens || s.SourceFactsMaxTokens != ws.SourceFactsMaxTokens ||
			s.SourceFactsMaxTokensPerObservation != ws.SourceFactsMaxTokensPerObservation {
			t.Fatalf("%s: settings go %+v python %+v", c.FactID, s, ws)
		}
		if s != consSettings {
			t.Fatalf("%s: settings %+v, the plan names %+v", c.FactID, s, consSettings)
		}
		var vec []float64
		if err := json.Unmarshal([]byte(c.Embedding), &vec); err != nil {
			t.Fatal(err)
		}
		gw := an.Analyze(c.Query, now).Window
		if (gw == nil) != (want.Window == nil) ||
			(gw != nil && (!gw.Start.Equal(pyTime(want.Window[0])) || !gw.End.Equal(pyTime(want.Window[1])))) {
			windowDeviations++
			t.Logf("%s: temporal window go %v python %v (dateparser, P3-D4)", c.FactID, gw, want.Window)
			continue
		}
		req := pipeline.ConsolidationRequest(&engine.RequestContext{Internal: true}, c.Bank, c.Query, c.Tags, s, vec)
		if req.ConnectionBudget == nil || *req.ConnectionBudget != 1 {
			t.Fatalf("%s: _connection_budget %v", c.FactID, req.ConnectionBudget)
		}
		got, err := svc.Recall(ctx, req)
		if err != nil {
			t.Errorf("%s: %v", c.FactID, err)
			continue
		}
		if d := diffConsolidation(want, got); len(d) > 0 {
			t.Errorf("%s (bank %s, tags %v, query %q):\n  %s", c.FactID, c.Bank, c.Tags, c.Query, strings.Join(d, "\n  "))
		}
		if len(got.Facts) > 0 {
			nonEmpty++
			if len(c.Tags) > 0 {
				nonEmptyTagged++
			}
		}
		if len(got.SourceFacts) > 0 {
			withSources++
		}
		if got.SourceFactsTruncated {
			truncated++
		}
	}
	if windowDeviations*100 > len(cases) {
		t.Errorf("%d of %d cases have a different temporal window (more than 1%%)", windowDeviations, len(cases))
	}
	var nTagged int
	for _, c := range cases {
		if len(c.Tags) > 0 {
			nTagged++
		}
	}
	if nTagged < consMinKind || len(cases)-nTagged < consMinKind {
		t.Errorf("%d tagged and %d untagged cases, want at least %d each", nTagged, len(cases)-nTagged, consMinKind)
	}
	t.Logf("%d cases (%d banks): %d tagged (%d with the fact's own tags), %d untagged; %d with observations (%d tagged), %d with source facts, %d truncated, %d window deviations",
		len(cases), len(bankOrder), nTagged, own, len(cases)-nTagged, nonEmpty, nonEmptyTagged, withSources, truncated, windowDeviations)
}

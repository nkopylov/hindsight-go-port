//go:build oracle && integration

package tools_test

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

var (
	perTool  = flag.Int("oracle.n", 200, "cases per tool per snapshot")
	snapSeed = flag.Uint64("oracle.seed", 511, "case generator seed")
)

const snapshotProfile = "exact"

var snapshotT0 = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

var snapshots = []struct{ scenario, bank string }{
	{"R02-mid-fresh-pages", "p5-r02"},
	{"R03-high-expand-read", "p5-r03"},
	{"R17-tags", "p5-r17"},
	{"R05-absent-before-recall", "p5-r05"},
}

// restore loads a pg_dump archive into a new database on the server behind admin and returns its URL.
func restore(t *testing.T, ctx context.Context, admin, name, archive string) string {
	t.Helper()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			return
		}
		defer func() { _ = c.Close(context.Background()) }()
		_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	dsn := u.String()
	bin, err := pgctl.FindBinDir()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_restore"), "--no-owner", "--no-privileges", "--exit-on-error",
		"-d", dsn, archive)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pg_restore %s: %v\n%s", archive, err, out)
	}
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
	return dsn
}

// startStub runs the scripted upstream (system-tests stub) for embeddings and returns its base URL.
func startStub(t *testing.T, root string) string {
	t.Helper()
	port, err := pgctl.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(root, "harness", "systest", ".venv", "bin", "python"), "-I",
		filepath.Join(root, "harness", "scripted", "run_stub.py"), "--rulebook",
		filepath.Join(root, "harness", "scripted", "rulebooks", "R02.py"), "--port", fmt.Sprint(port), "--log-dir", t.TempDir())
	cmd.Dir = root
	log, err := os.Create(filepath.Join(t.TempDir(), "stub.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for try := 0; ; try++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			_ = c.Close()
			break
		}
		if try == 300 {
			t.Fatalf("stub did not listen on %s", addr)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "http://" + addr
}

func profileEnv(t *testing.T, dsn, stub string) (map[string]string, []string) {
	t.Helper()
	p, err := proc.LoadProfile(filepath.Join(dbtest.RepoRoot(), "harness", "profiles"), snapshotProfile)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := p.Expand(map[string]string{"HSRUN_PORT": "0", "HSRUN_DATABASE_URL": dsn, "HSRUN_PROXY_URL": stub,
		"HSRUN_FLASHRANK_CACHE": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	var environ []string
	for _, e := range kv {
		k, v, _ := strings.Cut(e, "=")
		if strings.HasPrefix(k, "HINDSIGHT_API_") {
			env[k] = v
			environ = append(environ, e)
		}
	}
	slices.Sort(environ)
	return env, environ
}

type harness struct {
	e      *engine.Engine
	tools  *tools.Tools
	an     *temporal.Analyzer
	emb    *embeddings.Client
	vecs   map[string][]float64
	clockT time.Time
}

func newHarness(t *testing.T, ctx context.Context, dsn string, environ []string, clockFile string) *harness {
	t.Helper()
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
	clk, err := clock.NewFile(clockFile)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clk)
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
	emb, err := embeddings.Open(ctx, st, environ)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{e: e, an: an, emb: emb, vecs: map[string][]float64{}, clockT: snapshotT0}
	store := pgstore.New(e.Names)
	b := banks.New(e)
	svc := pipeline.New(pipeline.Deps{
		Static: st, Clock: e.Clock, Authenticate: e.Authenticate, Banks: b,
		BankConfig: func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
			return e.Resolver.BankConfig(ctx, bankID, true)
		},
		Pool: pl, Memories: store, Graph: pgstore.NewLinkExpansion(store, st),
		EmbedQuery: func(_ context.Context, q string) ([]float64, error) {
			v, ok := h.vecs[q]
			if !ok {
				return nil, fmt.Errorf("no stub vector for %q", q)
			}
			return v, nil
		},
		Analyzer: an, Reranker: ce, Encoding: enc, Enrich: store,
		ResolveTagGroups: entities.New(e, b).ResolveFuzzyTagGroups,
	})
	embedDocs := func(ctx context.Context, texts []string) ([][]float64, error) {
		return emb.Embed(ctx, texts, embeddings.Document)
	}
	h.tools = &tools.Tools{Names: e.Names, Store: store, MentalModels: mentalmodels.New(e, b, embedDocs), Recaller: svc, Encoding: enc, Static: st}
	return h
}

// seedModels adds mental models through the Go service: several sizes (for whole pages against
// snippets), an empty and a blank body, non-ASCII text, tags and a trigger.
func seedModels(t *testing.T, ctx context.Context, h *harness, bank string) {
	t.Helper()
	long := strings.Repeat("The depot garden has raised beds, a compost corner and a shed for tools. ", 22)
	uni := strings.Repeat("Ильзе выращивает тыквы у депо. Größe: 🎃 ", 40)
	trig := pyjson.NewOrderedMap()
	trig.Set("fact_types", []any{"world"})
	models := []mentalmodels.Create{
		{Name: "Pumpkins", SourceQuery: "Who grows pumpkins?", Content: "Ilse grows pumpkins behind the tram depot every autumn."},
		{Name: "Garden history", SourceQuery: "What is the garden's history?", Content: long, Tags: []string{"team:alpha"}},
		{Name: "Leeks", SourceQuery: "Who planted leeks?", Content: "", Tags: []string{"team:beta"}},
		{Name: "Blank page", SourceQuery: "Nothing yet", Content: "   \n\n  \t "},
		{Name: "Grüße aus dem Garten", SourceQuery: "Что растёт?", Content: uni, Tags: []string{"season:autumn"}},
		{Name: "Scoped world", SourceQuery: "World facts about the garden", Content: "Mats planted a row of leeks in January.",
			Tags: []string{"team:alpha", "season:autumn"}, Trigger: trig},
	}
	for i, m := range models {
		id := fmt.Sprintf("mm-p511-%d", i)
		m.ID = &id
		if _, err := h.tools.MentalModels.Create(ctx, &engine.RequestContext{Internal: true}, bank, m); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
}

// skew ages one model's read watermark, unstamps another, and gives one document tags its memories
// lack, so staleness and withheld sources are exercised.
func skew(t *testing.T, ctx context.Context, dsn, bank string) {
	t.Helper()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	for _, q := range []string{
		`UPDATE public.mental_models SET last_memory_seen_at = '2000-01-01T00:00:00Z' WHERE bank_id = $1 AND id = 'mm-p511-0'`,
		`UPDATE public.mental_models SET last_memory_seen_at = NULL WHERE bank_id = $1 AND id = 'mm-p511-5'`,
		`UPDATE public.documents SET tags = '{doc:hidden}' WHERE bank_id = $1 AND id = (SELECT min(id) FROM public.documents WHERE bank_id = $1)`,
	} {
		if _, err := c.Exec(ctx, q, bank); err != nil {
			t.Fatal(err)
		}
	}
}

type bankData struct {
	memoryIDs, observationIDs, modelIDs, tagVocab, words, phrases []string
	updatedAt                                                     []time.Time
}

func loadBank(t *testing.T, ctx context.Context, dsn, bank string) bankData {
	t.Helper()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	var d bankData
	rows, err := c.Query(ctx, `SELECT id::text, text, fact_type, COALESCE(tags, '{}'), updated_at FROM public.memory_units
		WHERE bank_id = $1 ORDER BY id`, bank)
	if err != nil {
		t.Fatal(err)
	}
	tagSet := map[string]bool{}
	wordSet := map[string]bool{}
	for rows.Next() {
		var id, text, ft string
		var tg []string
		var up time.Time
		if err := rows.Scan(&id, &text, &ft, &tg, &up); err != nil {
			t.Fatal(err)
		}
		if ft == "observation" {
			d.observationIDs = append(d.observationIDs, id)
		} else {
			d.memoryIDs = append(d.memoryIDs, id)
		}
		d.phrases = append(d.phrases, text)
		d.updatedAt = append(d.updatedAt, up)
		for _, x := range tg {
			tagSet[x] = true
		}
		for _, w := range strings.Fields(text) {
			wordSet[strings.Trim(w, ".,;:!?'\"()")] = true
		}
	}
	rows.Close()
	rows, err = c.Query(ctx, `SELECT id, name, COALESCE(tags, '{}') FROM public.mental_models WHERE bank_id = $1 ORDER BY id`, bank)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, name string
		var tg []string
		if err := rows.Scan(&id, &name, &tg); err != nil {
			t.Fatal(err)
		}
		d.modelIDs = append(d.modelIDs, id)
		d.phrases = append(d.phrases, name)
		for _, x := range tg {
			tagSet[x] = true
		}
	}
	rows.Close()
	rows, err = c.Query(ctx, `SELECT canonical_name FROM public.entities WHERE bank_id = $1 ORDER BY canonical_name`, bank)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		d.phrases = append(d.phrases, n)
	}
	rows.Close()
	for k := range tagSet {
		d.tagVocab = append(d.tagVocab, k)
	}
	slices.Sort(d.tagVocab)
	for k := range wordSet {
		if k != "" {
			d.words = append(d.words, k)
		}
	}
	slices.Sort(d.words)
	if len(d.memoryIDs) == 0 || len(d.modelIDs) == 0 {
		t.Fatalf("bank %s: %d memories, %d models", bank, len(d.memoryIDs), len(d.modelIDs))
	}
	return d
}

type gen struct {
	r *rand.Rand
	d bankData
}

func (g *gen) pick(l []string) string { return l[g.r.IntN(len(l))] }

func (g *gen) query() string {
	extra := []string{"What does Ilse grow?", "garden last October", "Who planted leeks in January?", "pumpkin harvest 2026",
		"Что растёт в саду?", "Kürbis Garten", "tram depot school", "garden {x} {{y}}", "leeks", "  spaced   query  "}
	switch g.r.IntN(5) {
	case 0:
		return g.pick(g.d.phrases)
	case 1:
		return g.pick(extra)
	default:
		n := 1 + g.r.IntN(4)
		w := make([]string, n)
		for i := range w {
			w[i] = g.pick(g.d.words)
		}
		return strings.Join(w, " ")
	}
}

func (g *gen) tagList() []string {
	vocab := append(slices.Clone(g.d.tagVocab), "team:gamma", "nope")
	var out []string
	for _, v := range vocab {
		if g.r.IntN(3) == 0 {
			out = append(out, v)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func (g *gen) group(depth int, fuzzy bool) any {
	if depth <= 1 || g.r.IntN(3) == 0 {
		leaf := map[string]any{"tags": g.tagList()}
		if g.r.IntN(2) == 0 {
			leaf["match"] = string(tags.Matches[g.r.IntN(len(tags.Matches))])
		}
		if fuzzy && g.r.IntN(3) == 0 {
			leaf["resolve"] = "fuzzy"
			leaf["tags"] = []string{g.pick([]string{"team:alpa", "team:betta", "season:autum", "tem:alpha"})}
		}
		return leaf
	}
	switch g.r.IntN(3) {
	case 0, 1:
		kids := make([]any, 1+g.r.IntN(3))
		for i := range kids {
			kids[i] = g.group(depth-1, fuzzy)
		}
		return map[string]any{[]string{"and", "or"}[g.r.IntN(2)]: kids}
	default:
		return map[string]any{"not": g.group(depth-1, fuzzy)}
	}
}

func (g *gen) groups(fuzzy bool) []any {
	out := []any{}
	for range 1 + g.r.IntN(2) {
		out = append(out, g.group(1+g.r.IntN(3), fuzzy))
	}
	return out
}

// filter fills tags, tags_match and tag_groups into c: none half the time.
func (g *gen) filter(c map[string]any, fuzzy bool) {
	if g.r.IntN(2) == 0 {
		return
	}
	if g.r.IntN(3) != 0 {
		c["tags"] = g.tagList()
	}
	c["tags_match"] = string(tags.Matches[g.r.IntN(len(tags.Matches))])
	if g.r.IntN(3) == 0 {
		c["tag_groups"] = g.groups(fuzzy)
	}
}

func (g *gen) window(c map[string]any) {
	if g.r.IntN(4) != 0 {
		return
	}
	at := func() string {
		base := g.d.updatedAt[g.r.IntN(len(g.d.updatedAt))]
		return base.Add(time.Duration(g.r.IntN(7)-3) * time.Second).UTC().Format(time.RFC3339Nano)
	}
	switch g.r.IntN(3) {
	case 0:
		c["created_after"] = at()
	case 1:
		c["created_before"] = at()
	default:
		c["created_after"], c["created_before"] = at(), at()
	}
}

func (g *gen) oneOf(vals ...int) int { return vals[g.r.IntN(len(vals))] }

func (g *gen) idsFor(src []string, max int) []string {
	out := []string{}
	for range g.r.IntN(max + 1) {
		out = append(out, g.pick(src))
	}
	return out
}

func (g *gen) memoryIDVariant() string {
	all := append(slices.Clone(g.d.memoryIDs), g.d.observationIDs...)
	id := g.pick(all)
	switch g.r.IntN(12) {
	case 0:
		return strings.ToUpper(id)
	case 1:
		return "{" + id + "}"
	case 2:
		return "urn:uuid:" + id
	case 3:
		return strings.ReplaceAll(id, "-", "")
	case 4:
		return g.pick([]string{"", "abc", "123", "not-a-uuid", " " + id, id + "0", "ilse"})
	case 5:
		return uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprint(g.r.Uint64()))).String()
	}
	return id
}

func (g *gen) cases(n int) []map[string]any {
	var out []map[string]any
	models := append(slices.Clone(g.d.modelIDs), "mm-missing")
	for i := range n {
		c := map[string]any{"tool": "search_mental_models", "query": g.query(), "max_results": 1 + g.r.IntN(8),
			"full_pages_max_tokens": g.oneOf(1, 5, 12, 40, 200, 400, 1000, 16000, g.r.IntN(900))}
		if i%4 == 3 {
			c["enable_text_search"] = false
		}
		g.filter(c, false)
		if g.r.IntN(3) == 0 {
			c["exclude_ids"] = g.idsFor(models, 3)
		}
		switch g.r.IntN(3) {
		case 0:
			c["watermark"] = "2000-01-01T00:00:00+00:00"
		case 1:
			c["watermark"] = "2100-01-01T00:00:00+00:00"
		}
		out = append(out, c)
	}
	for range n {
		c := map[string]any{"tool": "read_mental_models", "ids": g.idsFor(models, 6), "max_tokens": g.oneOf(1, 10, 40, 300, 700, 6000, g.r.IntN(2000))}
		if g.r.IntN(3) == 0 {
			c["tag_scope"] = g.groups(false)
		}
		out = append(out, c)
	}
	for range n {
		c := map[string]any{"tool": "search_observations", "query": g.query(), "max_tokens": g.oneOf(0, 1, 20, 100, 500, 5000),
			"pending_consolidation": g.oneOf(0, 0, 1, 9, 10, 57), "source_facts_max_tokens": g.oneOf(-1, -1, 0, 1, 30, 4096),
			"include_entities": g.r.IntN(3) != 0}
		g.filter(c, false)
		g.window(c)
		out = append(out, c)
	}
	factTypes := [][]string{nil, {}, {"world"}, {"experience"}, {"observation"}, {"world", "observation"}, {"experience", "world"}}
	for range n {
		c := map[string]any{"tool": "recall", "query": g.query(), "max_tokens": g.oneOf(1, 20, 100, 2048, 4096),
			"connection_budget": g.oneOf(1, 2, 4), "max_chunk_tokens": g.oneOf(0, 1, 5, 50, 1000), "include_chunks": g.r.IntN(4) != 0}
		if ft := factTypes[g.r.IntN(len(factTypes))]; ft != nil {
			c["fact_types"] = ft
		}
		g.filter(c, true)
		g.window(c)
		out = append(out, c)
	}
	for range n {
		ids := []string{}
		for range g.r.IntN(6) {
			ids = append(ids, g.memoryIDVariant())
		}
		if len(ids) > 1 && g.r.IntN(4) == 0 {
			ids = append(ids, ids[0])
		}
		c := map[string]any{"tool": "expand", "memory_ids": ids}
		g.filter(c, false)
		out = append(out, c)
	}
	return out
}

type pyAnswer struct {
	Out      *string           `json:"out"`
	Windows  [][]string        `json:"windows"`
	Returned []json.RawMessage `json:"returned"`
	Error    []string          `json:"error"`
}

func strs(v any) []string {
	switch x := v.(type) {
	case nil:
		return nil
	case []string:
		return x
	}
	panic(fmt.Sprintf("not a string list: %T", v))
}

func optTime(t *testing.T, v any) *time.Time {
	if v == nil {
		return nil
	}
	tt, err := time.Parse(time.RFC3339Nano, v.(string))
	if err != nil {
		t.Fatal(err)
	}
	return &tt
}

func parseGroups(t *testing.T, v any) []tags.Group {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	pv, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	g, err := tags.ParseGroups(pv)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func matchOf(c map[string]any) tags.Match {
	if m, ok := c["tags_match"].(string); ok {
		return tags.Match(m)
	}
	return tags.Any
}

func (h *harness) run(t *testing.T, ctx context.Context, bank string, c map[string]any) (*pyjson.OrderedMap, error) {
	rc := &engine.RequestContext{Internal: true}
	filter := tools.Filter{Tags: strs(c["tags"]), TagsMatch: matchOf(c), TagGroups: parseGroups(t, c["tag_groups"]),
		CreatedAfter: optTime(t, c["created_after"]), CreatedBefore: optTime(t, c["created_before"])}
	conn, err := h.e.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	switch c["tool"] {
	case "search_mental_models":
		q := c["query"].(string)
		return h.tools.SearchMentalModels(ctx, conn.Conn, bank, q, h.vecs[q], tools.MentalModelsOptions{
			MaxResults: c["max_results"].(int), FullPagesMaxTokens: c["full_pages_max_tokens"].(int),
			Tags: filter.Tags, TagsMatch: filter.TagsMatch, TagGroups: filter.TagGroups, ExcludeIDs: strs(c["exclude_ids"]),
			LastMemoryWriteAt: optTime(t, c["watermark"]), NoTextSearch: c["enable_text_search"] == false})
	case "read_mental_models":
		return h.tools.ReadMentalModels(ctx, conn.Conn, bank, strs(c["ids"]), c["max_tokens"].(int), parseGroups(t, c["tag_scope"]))
	case "search_observations":
		return h.tools.SearchObservations(ctx, rc, bank, c["query"].(string), tools.ObservationsOptions{Filter: filter,
			MaxTokens: c["max_tokens"].(int), PendingConsolidation: c["pending_consolidation"].(int),
			SourceFactsMaxTokens: c["source_facts_max_tokens"].(int), IncludeEntities: c["include_entities"].(bool)})
	case "recall":
		out, _, err := h.tools.Recall(ctx, rc, bank, c["query"].(string), tools.RecallOptions{Filter: filter,
			MaxTokens: c["max_tokens"].(int), ConnectionBudget: c["connection_budget"].(int),
			MaxChunkTokens: c["max_chunk_tokens"].(int), FactTypes: strs(c["fact_types"]), IncludeChunks: c["include_chunks"].(bool)})
		return out, err
	case "expand":
		return h.tools.Expand(ctx, conn.Conn, bank, strs(c["memory_ids"]), filter.Tags, filter.TagsMatch, filter.TagGroups)
	}
	t.Fatalf("unknown tool %v", c["tool"])
	return nil, nil
}

func pyTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	t, _ := time.ParseInLocation("2006-01-02T15:04:05.999999999", s, time.UTC)
	return t
}

func returnedJSON(t *testing.T, tool string, out *pyjson.OrderedMap) []string {
	got, err := tools.ReturnedMemories(tool, out)
	if err != nil {
		t.Fatal(err)
	}
	res := []string{}
	for _, m := range got {
		o := pyjson.NewOrderedMap()
		o.Set("id", m.ID)
		o.Set("text", m.Text)
		o.Set("fact_type", m.FactType)
		o.Set("context", m.Context)
		o.Set("occurred_start", m.OccurredStart)
		o.Set("occurred_end", m.OccurredEnd)
		s, err := pyjson.Dumps(o, pyjson.Options{})
		if err != nil {
			t.Fatal(err)
		}
		res = append(res, s)
	}
	return res
}

func canonical(t *testing.T, raw []json.RawMessage) []string {
	res := []string{}
	for _, r := range raw {
		v, err := pyjson.Loads(r)
		if err != nil {
			t.Fatal(err)
		}
		s, err := pyjson.Dumps(v, pyjson.Options{})
		if err != nil {
			t.Fatal(err)
		}
		res = append(res, s)
	}
	return res
}

type coverage map[string]int

func (cv coverage) note(tool string, out *pyjson.OrderedMap, s string) {
	cv[tool]++
	has := func(sub string) bool { return strings.Contains(s, sub) }
	switch tool {
	case "search_mental_models":
		if has(`"snippet"`) {
			cv["mm.snippet"]++
		}
		if has(`"No content yet."`) {
			cv["mm.empty_notice"]++
		}
		if has(`"staleness_reason": "new`) {
			cv["mm.stale"]++
		}
		if has(`"is_stale": false`) {
			cv["mm.fresh"]++
		}
		if has(`"count": 0`) {
			cv["mm.none"]++
		}
	case "read_mental_models":
		if has(`"not_read"`) {
			cv["read.not_read"]++
		}
		if has(`"error"`) {
			cv["read.error"]++
		}
	case "search_observations":
		if !has(`"count": 0`) {
			cv["obs.nonempty"]++
		}
		if has(`"source_fact_ids"`) {
			cv["obs.source_facts"]++
		}
		if has(`"entities"`) {
			cv["obs.entities"]++
		}
	case "recall":
		if !has(`"memories": []`) {
			cv["recall.nonempty"]++
		}
		if !has(`"chunks": {}`) {
			cv["recall.chunks"]++
		}
		if has(`"truncated": true`) {
			cv["recall.chunk_truncated"]++
		}
		if has(`"entities"`) {
			cv["recall.entities"]++
		}
	case "expand":
		for _, k := range []string{"Invalid memory_id format", "Memory not found", "No valid memory IDs", `"chunk"`, `"document"`,
			"source_withheld", "memory_ids is required", `"full_text"`, `"metadata"`} {
			if has(k) {
				cv["expand."+k]++
			}
		}
	}
}

// TestOracleOnSnapshot: on the databases Python leaves after R02, R03 and R17 (plus mental models
// created through the Go service), every tool's output for the generated arguments is byte-equal
// to the reference tool_* function's json.dumps(default=str, ensure_ascii=False) on the same
// database, both reading query vectors from the scripted stub and recall time from one clock file.
func TestOracleOnSnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	root := dbtest.RepoRoot()
	dir := os.Getenv("HS_P5_TOOLS_SNAPSHOT")
	if dir == "" {
		dir = filepath.Join(root, "runs", "p5", "tools-snapshot")
	}
	for _, s := range snapshots {
		if _, err := os.Stat(filepath.Join(dir, s.scenario+".dump")); err != nil {
			t.Fatalf("%v (build the snapshots: scripts/p5/tools-snapshot.sh)", err)
		}
	}
	admin := dbtest.URL(t)
	stub := startStub(t, root)

	cacheDir := filepath.Join(root, "runs", "cache", "faketime")
	lib, err := proc.FindFaketime(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	pre := proc.Preload{Lib: lib, ClockFile: filepath.Join(t.TempDir(), "clock.txt")}
	if runtime.GOOS == "darwin" {
		if pre.Shim, err = proc.BuildDarwinShim(filepath.Join(root, "harness", "faketime", "darwin_condwait.c"), cacheDir); err != nil {
			t.Fatal(err)
		}
	}
	if err := clock.WriteFile(pre.ClockFile, snapshotT0); err != nil {
		t.Fatal(err)
	}
	py, err := oracle.Start(oracle.Options{Script: filepath.Join(root, "tools", "pyoracle", "reflect_tools_server.py"),
		Timeout: 30 * time.Minute, Env: append(pre.Env(runtime.GOOS), "PYTHONHASHSEED=0")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(py.Close)

	cov := coverage{}
	var total, mismatches, windowDeviations int
	for si, s := range snapshots {
		dsn := restore(t, ctx, admin, fmt.Sprintf("p511_%d_%d", os.Getpid(), si), filepath.Join(dir, s.scenario+".dump"))
		env, environ := profileEnv(t, dsn, stub)
		h := newHarness(t, ctx, dsn, environ, pre.ClockFile)
		seedModels(t, ctx, h, s.bank)
		skew(t, ctx, dsn, s.bank)
		g := &gen{r: rand.New(rand.NewPCG(*snapSeed, uint64(si))), d: loadBank(t, ctx, dsn, s.bank)}
		cases := g.cases(*perTool)

		var queries []string
		for _, c := range cases {
			if q, ok := c["query"].(string); ok && !slices.Contains(queries, q) {
				queries = append(queries, q)
			}
		}
		vecs, err := h.emb.Embed(ctx, queries, embeddings.Query)
		if err != nil {
			t.Fatal(err)
		}
		pyVecs := map[string][]float64{}
		for i, q := range queries {
			h.vecs[q] = vecs[i]
			pyVecs[q] = vecs[i]
		}

		var want []pyAnswer
		if err := py.CallInto(ctx, "reflect.tools_on_db", map[string]any{"dsn": dsn, "env": env, "bank_id": s.bank,
			"embeddings": pyVecs, "cases": cases}, &want); err != nil {
			t.Fatalf("%s: %v", s.scenario, err)
		}
		if len(want) != len(cases) {
			t.Fatalf("%s: %d answers for %d cases", s.scenario, len(want), len(cases))
		}
		for i, c := range cases {
			total++
			w := want[i]
			tool := c["tool"].(string)
			if q, ok := c["query"].(string); ok && len(w.Windows) > 0 && (tool == "recall" || tool == "search_observations") {
				gw := h.an.Analyze(q, h.clockT).Window
				pw := w.Windows[0]
				if (gw == nil) != (pw == nil) || (gw != nil && (!gw.Start.Equal(pyTime(pw[0])) || !gw.End.Equal(pyTime(pw[1])))) {
					windowDeviations++
					t.Logf("%s case %d: temporal window go %v python %v (P3-D3)", s.scenario, i, gw, pw)
					continue
				}
			}
			out, err := h.run(t, ctx, s.bank, c)
			args, _ := json.Marshal(c)
			if w.Error != nil || err != nil {
				if w.Error == nil || err == nil {
					mismatches++
					t.Errorf("%s case %d %s: python error %v, go error %v", s.scenario, i, args, w.Error, err)
				}
				cov[tool+".error"]++
				continue
			}
			got, derr := pyjson.Dumps(out, pyjson.Options{DefaultStr: true})
			if derr != nil {
				t.Fatal(derr)
			}
			if got != *w.Out {
				mismatches++
				t.Errorf("%s case %d %s:\n  python %s\n  go     %s", s.scenario, i, args, *w.Out, got)
				continue
			}
			if tool == "recall" || tool == "expand" {
				if g, p := returnedJSON(t, tool, out), canonical(t, w.Returned); !slices.Equal(g, p) {
					mismatches++
					t.Errorf("%s case %d returned_memories:\n  python %v\n  go     %v", s.scenario, i, p, g)
				}
			}
			cov.note(tool, out, got)
		}
	}
	keys := make([]string, 0, len(cov))
	for k := range cov {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "\n  %-40s %d", k, cov[k])
	}
	t.Logf("%d cases, %d mismatches, %d temporal-window deviations; coverage:%s", total, mismatches, windowDeviations, b.String())
	if windowDeviations*100 > total {
		t.Errorf("%d of %d cases have a different temporal window (more than 1%%)", windowDeviations, total)
	}
}

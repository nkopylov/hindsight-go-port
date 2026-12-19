//go:build integration

package tools_test

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"testing"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// openingVec embeds only a text's first 60 words, as a real page vector covers only its opening.
func openingVec(text string) []float64 {
	v := make([]float64, 1536)
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for _, w := range words[:min(len(words), 60)] {
		h := fnv.New32a()
		_, _ = h.Write([]byte(w))
		v[h.Sum32()%1536]++
	}
	var n float64
	for _, x := range v {
		n += x * x
	}
	if n == 0 {
		v[0], n = 1, 1
	}
	for i := range v {
		v[i] /= math.Sqrt(n)
	}
	return v
}

type searchRig struct {
	tools *tools.Tools
	pool  *pool.Pool
	bank  string
}

func newSearchRig(t *testing.T) *searchRig {
	t.Helper()
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536,
		RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_URL=" + url, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy", "HINDSIGHT_API_RERANKER_PROVIDER=rrf", "HINDSIGHT_API_LLM_API_KEY=dummy"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	e := engine.New(cfg, p, apikey.None{Schema: "public"}, clock.Real{})
	enc, err := tokenizer.Get(cfg.Static.TokenizerEncoding)
	if err != nil {
		t.Fatal(err)
	}
	embed := func(_ context.Context, texts []string) ([][]float64, error) {
		out := make([][]float64, len(texts))
		for i, s := range texts {
			out[i] = openingVec(s)
		}
		return out, nil
	}
	tl := &tools.Tools{Names: e.Names, Store: pgstore.New(e.Names), MentalModels: mentalmodels.New(e, banks.New(e), embed),
		Encoding: enc, Static: &cfg.Static}
	return &searchRig{tools: tl, pool: p, bank: "l4p-" + ids.NewHex()[:8]}
}

func (r *searchRig) create(t *testing.T, name, content string, tagList []string) string {
	t.Helper()
	row, err := r.tools.MentalModels.Create(context.Background(), &engine.RequestContext{Internal: true}, r.bank,
		mentalmodels.Create{Name: name, SourceQuery: "q", Content: content, Tags: tagList})
	if err != nil {
		t.Fatal(err)
	}
	return row.ID
}

func (r *searchRig) search(t *testing.T, query string, o tools.MentalModelsOptions) []*pyjson.OrderedMap {
	t.Helper()
	ctx := context.Background()
	c, err := r.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if o.FullPagesMaxTokens == 0 {
		o.FullPagesMaxTokens = tools.DefaultMentalModelsSearchMaxTokens
	}
	res, err := r.tools.SearchMentalModels(ctx, c.Conn, r.bank, query, openingVec(query), o)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := res.Get("mental_models")
	out := []*pyjson.OrderedMap{}
	for _, m := range list.([]any) {
		out = append(out, m.(*pyjson.OrderedMap))
	}
	return out
}

func modelIDs(ms []*pyjson.OrderedMap) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		id, _ := m.Get("id")
		out[i] = id.(string)
	}
	return out
}

// Upstream test_mental_models.py::test_tool_search_mental_models_finds_an_answer_deep_in_a_long_page
// (d2e5e416e): the BM25 arm sees past the opening the page vector covers; exclude_ids reaches the
// ranking.
func TestSearchMentalModelsFindsAnAnswerDeepInALongPage(t *testing.T) {
	r := newSearchRig(t)
	filler := strings.Repeat("The team met weekly to review progress on the roadmap and staffing. ", 150)
	r.create(t, "Release tooling", strings.Repeat("Overview of the CI/CD release tooling and how builds get shipped. ", 5)+filler, nil)
	deep := r.create(t, "Team notes", filler+"Production deploys run through the zephyrgate pipeline.", nil)
	const query = "zephyrgate pipeline"
	if got := modelIDs(r.search(t, query, tools.MentalModelsOptions{MaxResults: 1, TagsMatch: tags.Any})); len(got) != 1 || got[0] != deep {
		t.Errorf("top hit %v, want %s", got, deep)
	}
	for _, id := range modelIDs(r.search(t, query, tools.MentalModelsOptions{MaxResults: 5, TagsMatch: tags.Any, ExcludeIDs: []string{deep}})) {
		if id == deep {
			t.Error("excluded model returned")
		}
	}
}

// Upstream test_reflect_tools.py::test_tool_search_mental_models_exact_empty_scope_selects_global_models.
func TestSearchMentalModelsExactEmptyScopeSelectsGlobalModels(t *testing.T) {
	r := newSearchRig(t)
	global := r.create(t, "Global summary", "A global summary of the bank.", nil)
	r.create(t, "Scoped summary", "A scoped summary of the bank.", []string{"user:a"})
	if got := modelIDs(r.search(t, "global summary", tools.MentalModelsOptions{MaxResults: 5, TagsMatch: tags.Exact})); len(got) != 1 || got[0] != global {
		t.Errorf("got %v, want only %s", got, global)
	}
}

// Upstream test_reflect_tools.py::test_tool_search_mental_models_honours_the_keyword_switch_and_clamps_the_limit:
// with the bank's keyword search off the ranking is vector-only, and max_results is held to 1-50.
func TestSearchMentalModelsKeywordSwitchAndClamp(t *testing.T) {
	r := newSearchRig(t)
	const query = "zephyrgate pipeline"
	near := r.create(t, "Overview", "Nothing that shares a word with the question.", nil)
	c, err := r.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Exec(context.Background(), "UPDATE public.mental_models SET embedding = $3::vector WHERE bank_id = $1 AND id = $2",
		r.bank, near, pyfmt.ReprFloatList(openingVec(query)))
	c.Release()
	if err != nil {
		t.Fatal(err)
	}
	deep := r.create(t, "Team notes", strings.Repeat("The team met weekly. ", 40)+"Deploys run through the zephyrgate pipeline.", nil)
	top := func(o tools.MentalModelsOptions) string {
		o.MaxResults, o.TagsMatch = 1, tags.Any
		return modelIDs(r.search(t, query, o))[0]
	}
	if got := top(tools.MentalModelsOptions{NoTextSearch: true}); got != near {
		t.Errorf("keyword search off: top %s, want the vector match %s", got, near)
	}
	if got := top(tools.MentalModelsOptions{}); got != deep {
		t.Errorf("keyword search on: top %s, want the keyword match %s", got, deep)
	}
	for i := range 53 {
		r.create(t, fmt.Sprintf("Garden note %d", i), fmt.Sprintf("Note %d about the zephyrgate garden.", i), nil)
	}
	if got := r.search(t, query, tools.MentalModelsOptions{MaxResults: 500, TagsMatch: tags.Any, FullPagesMaxTokens: 1}); len(got) != 50 {
		t.Errorf("%d models, want the clamp of 50", len(got))
	}
}

package pg

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// goldenStatements hands out a case's recorded statements in order.
type goldenStatements struct {
	t     *testing.T
	stmts []goldenStatement
	next  int
}

func (g *goldenStatements) take() (int, goldenStatement) {
	g.t.Helper()
	if g.next >= len(g.stmts) {
		g.t.Fatalf("Go issues statement %d, Python issued %d", g.next, len(g.stmts))
	}
	g.next++
	return g.next - 1, g.stmts[g.next-1]
}

func (g *goldenStatements) expect(kind string, got Statement) goldenStatement {
	g.t.Helper()
	i, want := g.take()
	compareStatement(g.t, i, want, kind, got)
	return want
}

func (g *goldenStatements) done() {
	g.t.Helper()
	if g.next != len(g.stmts) {
		g.t.Fatalf("Go issued %d statements, Python %d", g.next, len(g.stmts))
	}
}

// graphConfig is the Go configuration for the case's env, checked against the Python values.
func graphConfig(t *testing.T, c goldenCase) *config.StaticConfig {
	t.Helper()
	var env []string
	for k, v := range c.Env {
		env = append(env, k+"="+v)
	}
	cfg, err := config.Parse(env)
	if err != nil {
		t.Fatal(err)
	}
	st := &cfg.Static
	got := map[string]any{
		"graph_seed_min_similarity":       encodeArg(st.GraphSeedMinSimilarity),
		"link_expansion_per_entity_limit": st.LinkExpansionPerEntityLimit,
		"database_schema":                 st.DatabaseSchema,
	}
	want := map[string]any{}
	for k, v := range c.Config {
		want[k] = goldenField[any](t, v)
	}
	if w, g := canonJSON(t, want), canonJSON(t, got); w != g {
		t.Fatalf("config differs\npython %s    go %s", w, g)
	}
	return st
}

func caseFilter(t *testing.T, in map[string]json.RawMessage) RecallFilter {
	t.Helper()
	return RecallFilter{
		Tags:          goldenField[[]string](t, in["tags"]),
		TagsMatch:     tags.Match(goldenField[string](t, in["tags_match"])),
		TagGroups:     goldenGroups(t, in["tag_groups"]),
		CreatedAfter:  goldenTime(t, in["created_after"]),
		CreatedBefore: goldenTime(t, in["created_before"]),
	}
}

// withNulls is the case input with the optional keys an op does not record read as null.
func withNulls(in map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for _, k := range []string{"tags", "tags_match", "tag_groups", "created_after", "created_before", "ids", "seed_rows"} {
		out[k] = json.RawMessage("null")
	}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func checkGridB(t *testing.T, s *Store, c goldenCase) {
	st := graphConfig(t, c)
	in := withNulls(c.Input)
	c.Input = in
	ctx := fq.WithSchema(context.Background(), goldenField[string](t, in["schema"]))
	bank := goldenField[string](t, in["bank_id"])
	ids := goldenField[[]string](t, in["ids"])
	g := &goldenStatements{t: t, stmts: c.Statements}
	switch op := goldenField[string](t, in["op"]); op {
	case "graph":
		checkGraph(t, ctx, s, st, c, g)
	case "chunks":
		g.expect("recall_chunks", s.RecallChunksSQL(ctx, ids))
	case "obs_chunk_ids":
		g.expect("observation_chunk_ids", s.ObservationChunkIDsSQL(ctx, ids))
	case "obs_sources":
		g.expect("observation_sources", s.ObservationSourcesSQL(ctx, ids))
	case "source_facts":
		g.expect("source_facts", s.SourceFactsSQL(ctx, bank, ids))
	case "entity_map":
		if stmt, ok := s.EntityMapSQL(ctx, ids); ok {
			g.expect("entity_map", stmt)
		}
	case "get_memories":
		if stmt, ok := s.GetMemoriesSQL(ctx, bank, ids); ok {
			g.expect("get_memories", stmt)
		}
	case "visible_docs":
		var docs []string
		for _, d := range goldenField[[]*string](t, in["document_ids"]) {
			if d == nil {
				docs = append(docs, "")
			} else {
				docs = append(docs, *d)
			}
		}
		for _, stmt := range s.VisibleDocumentsSQL(ctx, bank, docs, caseFilter(t, in)) {
			g.expect("documents_tags", stmt)
		}
	default:
		t.Fatalf("unknown op %q", op)
	}
	g.done()
}

func checkGraph(t *testing.T, ctx context.Context, s *Store, st *config.StaticConfig, c goldenCase, g *goldenStatements) {
	in := c.Input
	factType := goldenField[string](t, in["fact_type"])
	filter := caseFilter(t, in)
	seeds := len(goldenField[[]json.RawMessage](t, in["seed_rows"]))
	if !goldenField[bool](t, in["preselected"]) {
		stmt, err := s.GraphSeedsSQL(ctx, GraphSeedsQuery{
			QueryEmbedding: goldenField[string](t, in["query_embedding"]),
			BankID:         goldenField[string](t, in["bank_id"]),
			FactType:       factType,
			Threshold:      st.GraphSeedMinSimilarity,
			Limit:          GraphSeedLimit,
			RecallFilter:   filter,
		})
		if err != nil {
			t.Fatal(err)
		}
		want := g.expect("graph_seeds", stmt)
		seeds = *want.Response.RowCount
	}
	if seeds == 0 {
		return
	}
	_, want := g.take()
	g.next--
	args := goldenField[[]json.RawMessage](t, want.Args)
	q := GraphExpansionQuery{
		SeedIDs:        goldenField[[]string](t, args[0]),
		FactType:       factType,
		Budget:         goldenField[int](t, in["budget"]),
		PerEntityLimit: st.LinkExpansionPerEntityLimit,
		CreatedAfter:   filter.CreatedAfter,
		CreatedBefore:  filter.CreatedBefore,
	}
	if len(q.SeedIDs) == 0 || len(q.SeedIDs) > seeds {
		t.Fatalf("%d seed ids from %d seed rows", len(q.SeedIDs), seeds)
	}
	kind := "graph_expand"
	if factType == "observation" {
		kind = "graph_expand_observation"
	}
	want = g.expect(kind, s.GraphExpansionSQL(ctx, q))
	if want.Response != nil && want.Response.Error == "TimeoutError" && factType != "observation" {
		g.expect("graph_expand_fallback", s.GraphExpansionFallbackSQL(ctx, q))
	}
}

func checkGridC(t *testing.T, s *Store, c goldenCase) {
	in := c.Input
	ctx := fq.WithSchema(context.Background(), goldenField[string](t, in["schema"]))
	bank := goldenField[string](t, in["bank_id"])
	banks := s.Names.Table(ctx, "banks")
	g := &goldenStatements{t: t, stmts: c.Statements}
	profile := Statement{SQL: BankProfileSQL(banks), Args: []any{bank}}
	g.expect("bank_profile", profile)
	if !goldenField[bool](t, in["profile_found"]) {
		g.expect("bank_alias", Statement{SQL: BankAliasTargetSQL(s.Names.Table(ctx, "bank_aliases")), Args: []any{bank}})
	}
	g.expect("bank_profile", profile)
	listTags := func(pattern string, limit, offset int64, groups []tags.Group) {
		total, page, err := s.ListTagsSQL(ctx, bank, pattern, limit, offset, groups)
		if err != nil {
			t.Fatal(err)
		}
		g.expect("list_tags_total", total)
		g.expect("list_tags_page", page)
	}
	if goldenField[bool](t, in["fuzzy"]) {
		listTags("", tags.MaxVocabulary, 0, nil)
	}
	g.expect("bank_config", Statement{SQL: configresolver.BankConfigSQL(banks), Args: []any{bank}})
	if goldenField[bool](t, in["empty_result"]) {
		g.expect("bank_exists", Statement{SQL: BankExistsSQL(banks), Args: []any{bank}})
	}
	if lt := goldenField[map[string]json.RawMessage](t, in["list_tags"]); lt != nil {
		var pattern string
		if p := goldenField[*string](t, lt["pattern"]); p != nil {
			pattern = *p
		}
		listTags(pattern, goldenField[int64](t, lt["limit"]), goldenField[int64](t, lt["offset"]), goldenGroups(t, lt["tag_groups"]))
	}
	g.done()
}

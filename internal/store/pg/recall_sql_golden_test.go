package pg

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

const goldenSQLDir = "../../../testdata/recall/sql"

var goldenGrids = []struct {
	name     string
	minCases int
	check    func(t *testing.T, s *Store, c goldenCase)
}{
	{"a", 1000, checkGridA},
	{"b", 1000, checkGridB},
	{"c", 100, checkGridC},
}

type goldenStatement struct {
	Kind     string          `json:"kind"`
	SQL      string          `json:"sql"`
	Args     json.RawMessage `json:"args"`
	Response *struct {
		Error    string `json:"error"`
		RowCount *int   `json:"row_count"`
		Rows     []struct {
			Ord       int             `json:"ord"`
			HasLexeme bool            `json:"has_lexeme"`
			DF        json.RawMessage `json:"df"`
		} `json:"rows"`
	} `json:"response"`
}

type goldenCase struct {
	ID         string                     `json:"id"`
	Env        map[string]string          `json:"env"`
	Config     map[string]json.RawMessage `json:"config"`
	Input      map[string]json.RawMessage `json:"input"`
	Statements []goldenStatement          `json:"statements"`
}

func TestRecallSQLGolden(t *testing.T) {
	s := New(fq.Names{Configured: "public"})
	for _, g := range goldenGrids {
		t.Run(g.name, func(t *testing.T) {
			files, err := filepath.Glob(filepath.Join(goldenSQLDir, g.name, "*.json"))
			if err != nil {
				t.Fatal(err)
			}
			var cases []goldenCase
			for _, f := range files {
				raw, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				var chunk []goldenCase
				if err := json.Unmarshal(raw, &chunk); err != nil {
					t.Fatalf("%s: %v", f, err)
				}
				cases = append(cases, chunk...)
			}
			if len(cases) < g.minCases {
				t.Fatalf("grid %s has %d cases, want >= %d (regenerate with tools/pyoracle/gen_recall_sql.py)", g.name, len(cases), g.minCases)
			}
			statements := 0
			for _, c := range cases {
				statements += len(c.Statements)
				t.Run(c.ID, func(t *testing.T) { g.check(t, s, c) })
			}
			t.Logf("grid %s: %d cases, %d statements", g.name, len(cases), statements)
		})
	}
}

var quotedSchema = regexp.MustCompile(`"([a-z_][a-z0-9_]*)"\.`)

// dv07 maps Go's always-quoted schema back to the unquoted form 1.3.0 writes for a lowercase
// schema name.
func dv07(sql string) string { return quotedSchema.ReplaceAllString(sql, "$1.") }

var distanceSubquery = regexp.MustCompile(`\s+FROM \(\s*SELECT [a-z_,\s]+, ?\s*embedding <=> \$1::vector AS distance\s+FROM `)

// twoDistances maps the statements that compute each distance once (DV-62) back to upstream's text.
func twoDistances(sql string) string {
	sql = strings.ReplaceAll(sql, "1 - distance AS similarity", "1 - (embedding <=> $1::vector) AS similarity")
	sql = distanceSubquery.ReplaceAllStringFunc(sql, func(m string) string {
		return m[strings.LastIndex(m, "distance")+len("distance"):]
	})
	sql = strings.ReplaceAll(sql, "ORDER BY distance", "ORDER BY embedding <=> $1::vector")
	sql = strings.ReplaceAll(sql, ") AS nearest) AS semantic_", ") AS semantic_")
	sql = strings.ReplaceAll(sql, "\n            ) by_distance\n", "\n")
	return strings.ReplaceAll(sql, "\n        ) nearest\n        ) temporal_", "\n        ) temporal_")
}

func encodeArg(v any) any {
	switch x := v.(type) {
	case nil, bool, int, int64, string:
		return x
	case float64:
		return map[string]string{"float": pyfmt.FloatRepr(x)}
	case time.Time:
		return map[string]string{"datetime": pyfmt.Isoformat(x)}
	case []string:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = e
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = encodeArg(e)
		}
		return out
	}
	panic(fmt.Sprintf("encodeArg: %T", v))
}

func canonJSON(t *testing.T, v any) string {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func compareStatement(t *testing.T, i int, want goldenStatement, kind string, got Statement) {
	t.Helper()
	if want.Kind != kind {
		t.Fatalf("statement %d: golden %s, Go %s", i, want.Kind, kind)
	}
	if g := twoDistances(dv07(got.SQL)); g != want.SQL {
		t.Errorf("statement %d (%s) SQL differs\npython %q\n    go %q", i, kind, want.SQL, g)
	}
	var wantArgs any
	if err := json.Unmarshal(want.Args, &wantArgs); err != nil {
		t.Fatal(err)
	}
	if w, g := canonJSON(t, wantArgs), canonJSON(t, encodeArg(got.Args)); w != g {
		t.Errorf("statement %d (%s) args differ\npython %s    go %s", i, kind, w, g)
	}
}

func goldenFloat(t *testing.T, raw json.RawMessage) *float64 {
	t.Helper()
	var v *struct {
		Float string `json:"float"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v == nil {
		return nil
	}
	f, err := strconv.ParseFloat(v.Float, 64)
	if err != nil {
		t.Fatal(err)
	}
	return &f
}

func goldenTime(t *testing.T, raw json.RawMessage) *time.Time {
	t.Helper()
	var v *struct {
		Datetime string `json:"datetime"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v == nil {
		return nil
	}
	d, err := pyiso.FromISOFormat(v.Datetime)
	if err != nil {
		t.Fatal(err)
	}
	tm := d.Time()
	return &tm
}

func goldenField[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func goldenGroups(t *testing.T, raw json.RawMessage) []tags.Group {
	t.Helper()
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	if v == nil {
		return nil
	}
	g, err := tags.ParseGroups(v)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// goldenConfig is the Go configuration for the case's env overrides, checked against the
// values the Python config resolved.
func goldenConfig(t *testing.T, c goldenCase) *config.StaticConfig {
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
		"semantic_min_similarity":               encodeArg(st.SemanticMinSimilarity),
		"bm25_min_score":                        encodeArg(st.Bm25MinScore),
		"graph_seed_min_similarity":             encodeArg(st.GraphSeedMinSimilarity),
		"bm25_max_query_terms":                  st.Bm25MaxQueryTerms,
		"bm25_selective_terms":                  st.Bm25SelectiveTerms,
		"text_search_extension":                 st.TextSearchExtension,
		"text_search_extension_native_language": st.TextSearchExtensionNativeLanguage,
		"database_schema":                       st.DatabaseSchema,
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

func checkGridA(t *testing.T, s *Store, c goldenCase) {
	ctx := context.Background()
	st := goldenConfig(t, c)
	in := c.Input
	filter := RecallFilter{
		Tags:          goldenField[[]string](t, in["tags"]),
		TagsMatch:     tags.Match(goldenField[string](t, in["tags_match"])),
		TagGroups:     goldenGroups(t, in["tag_groups"]),
		CreatedAfter:  goldenTime(t, in["created_after"]),
		CreatedBefore: goldenTime(t, in["created_before"]),
	}
	emb := goldenField[string](t, in["query_embedding"])
	bank := goldenField[string](t, in["bank_id"])
	factTypes := goldenField[[]string](t, in["fact_types"])
	limit := goldenField[int](t, in["limit"])
	stmts := c.Statements
	next := 0
	take := func() goldenStatement {
		t.Helper()
		if next >= len(stmts) {
			t.Fatalf("Go issues statement %d, Python issued %d", next, len(stmts))
		}
		next++
		return stmts[next-1]
	}

	tokens := BM25Tokens(goldenField[string](t, in["query_text"]), goldenField[bool](t, in["enable_text_search"]))
	bm25Text := ""
	if len(tokens) > 0 {
		selected := tokens
		if st.TextSearchExtension == "native" && NeedsTermSelection(tokens, st.Bm25MaxQueryTerms, st.TextSearchExtensionNativeMaxTermDocFreq, st.Bm25SelectiveTerms) {
			want := take()
			compareStatement(t, next-1, want, "bm25_term_df",
				s.TermDFSQL(ctx, tokens, "memory_units", st.TextSearchExtensionNativeLanguage))
			var rows []TermDF
			if want.Response != nil && want.Response.Error == "" {
				for _, r := range want.Response.Rows {
					rows = append(rows, TermDF{Ord: r.Ord, HasLexeme: r.HasLexeme, DF: *goldenFloat(t, r.DF)})
				}
			}
			selected = SelectSelectiveTokens(tokens, rows, st.Bm25MaxQueryTerms, st.TextSearchExtensionNativeMaxTermDocFreq)
		}
		bm25Text = BM25QueryText(selected, st.Bm25MaxQueryTerms)
	}

	semMin := st.SemanticMinSimilarity
	if v := goldenFloat(t, in["min_semantic"]); v != nil {
		semMin = *v
	}
	bm25Min := st.Bm25MinScore
	if v := goldenFloat(t, in["min_keyword"]); v != nil {
		bm25Min = *v
	}
	var seedMin *float64
	if goldenField[bool](t, in["enable_graph"]) {
		seedMin = &st.GraphSeedMinSimilarity
	}
	sem, err := s.SemanticBM25SQL(ctx, SemanticBM25Query{
		QueryEmbedding: emb,
		BankID:         bank,
		FactTypes:      factTypes,
		Limit:          limit,
		RecallFilter:   filter,
		MinSimilarity:  semMin,
		MinKeyword:     bm25Min,
		SemanticFetch:  SemanticFetch(limit, GraphSeedThreshold(seedMin, semMin)),
		BM25:           len(tokens) > 0,
		BM25Text:       bm25Text,
		BM25Language:   st.TextSearchExtensionNativeLanguage,
	})
	if err != nil {
		t.Fatal(err)
	}
	compareStatement(t, next, take(), "semantic_bm25", sem)

	window := goldenField[[]json.RawMessage](t, in["temporal_window"])
	if window != nil {
		tq := TemporalQuery{
			QueryEmbedding: emb,
			BankID:         bank,
			FactTypes:      factTypes,
			Start:          *goldenTime(t, window[0]),
			End:            *goldenTime(t, window[1]),
			Threshold:      *goldenFloat(t, in["temporal_semantic_threshold"]),
			RecallFilter:   filter,
		}
		pool, err := s.TemporalPoolSQL(ctx, tq)
		if err != nil {
			t.Fatal(err)
		}
		compareStatement(t, next, take(), "temporal_pool", pool)
		for next < len(stmts) {
			want := take()
			args := goldenField[[]json.RawMessage](t, want.Args)
			if len(args) < 3 {
				t.Fatalf("statement %d: %d args", next-1, len(args))
			}
			got, err := s.TemporalNeighborsSQL(ctx, tq, goldenField[string](t, args[2]), goldenField[[]string](t, args[1]))
			if err != nil {
				t.Fatal(err)
			}
			compareStatement(t, next-1, want, "temporal_neighbors", got)
		}
	}
	if next != len(stmts) {
		t.Fatalf("Go issued %d statements, Python %d", next, len(stmts))
	}
}

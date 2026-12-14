//go:build integration

package observationtree_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
)

// seeder writes observations straight into the tables, as the reference's API test does: each
// observation is backed by one fact naming the subject's entities (or, with direct, carries them
// itself).
type seeder struct {
	b    strings.Builder
	unit int
	ents map[string]string
}

func q(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func pgArray(xs []string) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = `"` + strings.ReplaceAll(strings.ReplaceAll(x, `\`, `\\`), `"`, `\"`) + `"`
	}
	return q("{" + strings.Join(parts, ",") + "}")
}

func (s *seeder) id() string {
	s.unit++
	return fmt.Sprintf("00000000-0000-4000-8000-%012x", s.unit)
}

func (s *seeder) entity(bank, name string) string {
	key := bank + "\x00" + strings.ToLower(name)
	if id, ok := s.ents[key]; ok {
		return id
	}
	id := s.id()
	s.ents[key] = id
	fmt.Fprintf(&s.b, "INSERT INTO public.entities (id, canonical_name, bank_id) VALUES (%s, %s, %s);\n", q(id), q(name), q(bank))
	return id
}

type seedObs struct {
	text      string
	entities  []string
	tags      []string
	proof     int
	mentioned string
	occurred  [2]string
	updated   string
	direct    bool
}

func (s *seeder) add(bank string, o seedObs) {
	var eids []string
	for _, e := range o.entities {
		eids = append(eids, s.entity(bank, e))
	}
	obsID := s.id()
	sources := "'{}'"
	if !o.direct {
		fact := s.id()
		fmt.Fprintf(&s.b, "INSERT INTO public.memory_units (id, bank_id, text, fact_type, created_at, updated_at) VALUES (%s, %s, %s, 'world', '2026-10-01T00:00:00Z', '2026-10-01T00:00:00Z');\n",
			q(fact), q(bank), q("fact for "+o.text))
		for _, e := range eids {
			fmt.Fprintf(&s.b, "INSERT INTO public.unit_entities (unit_id, entity_id) VALUES (%s, %s);\n", q(fact), q(e))
		}
		sources = q("{" + fact + "}")
	}
	opt := func(v string) string {
		if v == "" {
			return "NULL"
		}
		return q(v)
	}
	updated := o.updated
	if updated == "" {
		updated = "2026-10-06T00:00:00Z"
	}
	fmt.Fprintf(&s.b, "INSERT INTO public.memory_units (id, bank_id, text, fact_type, source_memory_ids, proof_count, mentioned_at, occurred_start, occurred_end, tags, created_at, updated_at) "+
		"VALUES (%s, %s, %s, 'observation', %s, %d, %s, %s, %s, %s, '2026-10-01T00:00:00Z', %s);\n",
		q(obsID), q(bank), q(o.text), sources, o.proof, opt(o.mentioned), opt(o.occurred[0]), opt(o.occurred[1]), pgArray(o.tags), q(updated))
	if o.direct {
		for _, e := range eids {
			fmt.Fprintf(&s.b, "INSERT INTO public.unit_entities (unit_id, entity_id) VALUES (%s, %s);\n", q(obsID), q(e))
		}
	}
}

func (s *seeder) subject(bank, subject string, entities []string, count int, tags []string) {
	for i := range count {
		s.add(bank, seedObs{text: fmt.Sprintf("%s observation %d", subject, i), entities: entities, tags: tags, proof: 1,
			mentioned: "2026-10-05T12:00:00Z"})
	}
}

func fixture() string {
	s := &seeder{ents: map[string]string{}}
	s.b.WriteString("BEGIN;\n")
	four := [][2]any{{"redis", []string{"Redis", "TTL"}}, {"postgres", []string{"Postgres", "locking"}}, {"gpu", []string{"GPU", "vLLM"}}, {"s3", []string{"S3", "bucket"}}}
	for _, sub := range four {
		s.subject("ot-main", sub[0].(string), sub[1].([]string), 40, nil)
	}
	s.subject("ot-scope", "redis", []string{"Redis"}, 5, []string{"team:a"})
	s.subject("ot-scope", "gpu", []string{"GPU"}, 4, []string{"team:b"})
	s.subject("ot-scope", "s3", []string{"S3"}, 3, []string{"team:a", "team:b"})
	s.subject("ot-scope", "misc", []string{"Misc"}, 2, nil)
	// A zoned bank with uneven subjects, direct and inherited entities, id-like and role entities,
	// spans, placeholder years and observations without any usable entity.
	for i := range 260 {
		subj := i % 9
		if i%5 == 0 {
			subj = 0
		}
		ents := []string{fmt.Sprintf("Topic%d", subj), fmt.Sprintf("Detail%d-%d", subj, i%4), fmt.Sprintf("PR #%d", i), "user"}
		if i%7 == 0 {
			ents = append(ents, "Shared")
		}
		if i%23 == 0 {
			ents = []string{fmt.Sprintf("oneoff-%d", i)}
		}
		o := seedObs{text: fmt.Sprintf("zoned  fact\n%d — Ünïcödé", i), entities: ents, tags: []string{fmt.Sprintf("t%d", i%3)},
			proof: i % 6, direct: i%4 == 0, updated: fmt.Sprintf("2026-%02d-%02dT%02d:30:00.25Z", 1+i%12, 1+i%28, i%24)}
		switch i % 6 {
		case 0:
			o.occurred = [2]string{fmt.Sprintf("2026-%02d-01T23:30:00Z", 1+i%12), fmt.Sprintf("2026-%02d-03T08:00:00Z", 1+i%12)}
		case 1:
			o.occurred = [2]string{"0001-01-01T00:00:00Z", ""}
			o.mentioned = fmt.Sprintf("2026-03-%02dT22:15:00Z", 1+i%28)
		case 2:
			o.mentioned = "9999-12-31T00:00:00Z"
		default:
			o.mentioned = fmt.Sprintf("2026-%02d-%02dT23:59:00Z", 1+i%12, 1+i%28)
		}
		s.add("ot-tz", o)
	}
	s.b.WriteString("COMMIT;\n")
	return s.b.String()
}

func entry(id, path string) *httpdiff.Entry {
	return &httpdiff.Entry{ID: id, Method: http.MethodGet, Path: path, Bytes: true}
}

func corpus() (setup, main []*httpdiff.Entry) {
	for _, b := range []string{"ot-main", "ot-empty", "ot-scope", "ot-tz"} {
		setup = append(setup, &httpdiff.Entry{ID: "put-" + b, Method: http.MethodPut, Path: "/v1/default/banks/" + b, JSON: json.RawMessage(`{}`)})
	}
	setup = append(setup, &httpdiff.Entry{ID: "tz-config", Method: http.MethodPatch, Path: "/v1/default/banks/ot-tz/config",
		JSON: json.RawMessage(`{"updates":{"default_timezone":"Europe/Berlin"}}`)})
	tree := func(bank string) string { return "/v1/default/banks/" + bank + "/observations/tree" }
	groups := url.QueryEscape(`[{"tags": ["team:b"], "match": "any_strict"}, {"not": {"tags": ["team:a"]}}]`)
	main = []*httpdiff.Entry{
		entry("main", tree("ot-main")),
		entry("empty", tree("ot-empty")),
		entry("tz", tree("ot-tz")),
		entry("tz-t0", tree("ot-tz")+"?tags=t0"),
		entry("tz-t0-t1-any", tree("ot-tz")+"?tags=t0&tags=t1&tags_match=any"),
		entry("scope-all", tree("ot-scope")),
		entry("scope-a-any-strict", tree("ot-scope")+"?tags=team:a&tags_match=any_strict"),
		entry("scope-a-any", tree("ot-scope")+"?tags=team:a"),
		entry("scope-ab-all-strict", tree("ot-scope")+"?tags=team:a&tags=team:b&tags_match=all_strict"),
		entry("scope-ab-all", tree("ot-scope")+"?tags=team:a&tags=team:b&tags_match=all"),
		entry("scope-exact-empty", tree("ot-scope")+"?tags_match=exact"),
		entry("scope-groups", tree("ot-scope")+"?tag_groups="+groups),
		entry("scope-groups-blank", tree("ot-scope")+"?tag_groups=%20"),
		entry("scope-tags-and-groups-400", tree("ot-scope")+"?tags=team:a&tag_groups="+groups),
		{ID: "scope-bad-json-groups-400", Method: http.MethodGet, Path: tree("ot-scope") + "?tag_groups=%7Bnot-json", Ignore: []string{"detail"}},
		{ID: "scope-bad-tree-groups-400", Method: http.MethodGet, Path: tree("ot-scope") + "?tag_groups=" + url.QueryEscape(`[{"tags": "x"}]`), Ignore: []string{"detail"}},
		entry("scope-bad-match-422", tree("ot-scope")+"?tags=team:a&tags_match=sometimes"),
		entry("unknown-bank-404", tree("ot-nope")),
	}
	return setup, main
}

func goTree(t *testing.T, bank, query string) map[string]any {
	t.Helper()
	resp, err := http.Get(os.Getenv("HSRUN_B_URL") + "/v1/default/banks/" + bank + "/observations/tree" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("%s: %d %s", bank, resp.StatusCode, raw)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("content-type %q", ct)
	}
	var tree map[string]any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	return tree
}

func files(folder map[string]any) []map[string]any {
	var out []map[string]any
	for _, f := range folder["files"].([]any) {
		out = append(out, f.(map[string]any))
	}
	for _, sub := range folder["folders"].([]any) {
		out = append(out, files(sub.(map[string]any))...)
	}
	return out
}

// TestTreeVsPython seeds the same observations on both sides of an hsrun pair (Python reference
// on A, Go on B) and compares GET /observations/tree byte for byte: a plain bank, an empty one,
// a zoned one and tag scopes (tags, tags_match, tag_groups and their refusals).
func TestTreeVsPython(t *testing.T) {
	for _, k := range []string{"HSRUN_A_URL", "HSRUN_B_URL", "HSRUN_A_DATABASE_URL", "HSRUN_B_DATABASE_URL", "HSRUN_T0"} {
		if os.Getenv(k) == "" {
			t.Skipf("%s unset: run under hsrun pair", k)
		}
	}
	if os.Getenv("HSRUN_A_KIND") != "python" {
		t.Skip("side A must be the Python reference")
	}
	t0, err := clock.Parse(os.Getenv("HSRUN_T0"))
	if err != nil {
		t.Fatal(err)
	}
	rules, err := httpdiff.LoadRules(filepath.Join(dbtest.RepoRoot(), "docs", "unstable-orders.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := httpdiff.Config{
		A:  &httpdiff.Side{Name: "A", Kind: "python", BaseURL: os.Getenv("HSRUN_A_URL")},
		B:  &httpdiff.Side{Name: "B", Kind: os.Getenv("HSRUN_B_KIND"), BaseURL: os.Getenv("HSRUN_B_URL")},
		T0: t0, Rules: rules, Client: httpdiff.NewClient(),
	}
	replay := func(step string, entries []*httpdiff.Entry) {
		t.Helper()
		c := cfg
		c.Entries = entries
		rep, err := httpdiff.Run(context.Background(), &c)
		if err != nil {
			t.Fatal(err)
		}
		if dir := os.Getenv("HS_OBSTREE_OUT"); dir != "" {
			if err := rep.Write(filepath.Join(dir, step)); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s: %d requests, %d differing", step, rep.Requests, rep.Differing)
		if rep.Differing > 0 {
			t.Fatalf("%s: %d of %d responses differ\n%s", step, rep.Differing, rep.Requests, rep.Text())
		}
	}
	setup, main := corpus()
	replay("setup", setup)
	sql := fixture()
	ctx := context.Background()
	for _, u := range []string{os.Getenv("HSRUN_A_DATABASE_URL"), os.Getenv("HSRUN_B_DATABASE_URL")} {
		conn, err := pgx.Connect(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, sql)
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	replay("corpus", main)

	t.Run("GroupsObservationsIntoTopicFiles", func(t *testing.T) {
		tree := goTree(t, "ot-main", "")
		if tree["observation_count"].(float64) != 160 {
			t.Fatalf("observation_count %v", tree["observation_count"])
		}
		var placed, want []string
		var topics, indexes int
		for _, f := range files(tree) {
			if f["kind"] == "index" {
				indexes++
				if f["path"] != "index.md" {
					t.Errorf("index at %v", f["path"])
				}
				continue
			}
			topics++
			subj := map[string]bool{}
			for _, o := range f["observations"].([]any) {
				text := o.(map[string]any)["text"].(string)
				placed = append(placed, text)
				subj[strings.Fields(text)[0]] = true
			}
			if len(subj) != 1 {
				t.Errorf("%v mixes subjects %v", f["path"], subj)
			}
			if !strings.Contains(f["content"].(string), "(2026-10-05 12:00 · 1 source)") {
				t.Errorf("%v lacks the dated line", f["path"])
			}
		}
		for _, s := range []string{"redis", "postgres", "gpu", "s3"} {
			for i := range 40 {
				want = append(want, fmt.Sprintf("%s observation %d", s, i))
			}
		}
		slices.Sort(placed)
		slices.Sort(want)
		if !slices.Equal(placed, want) || topics != 4 || indexes != 1 {
			t.Fatalf("placed %d, topics %d, indexes %d", len(placed), topics, indexes)
		}
	})
	t.Run("EmptyBank", func(t *testing.T) {
		tree := goTree(t, "ot-empty", "")
		fs := files(tree)
		if tree["observation_count"].(float64) != 0 || len(fs) != 1 || fs[0]["path"] != "index.md" {
			t.Fatalf("%v", tree)
		}
	})
	t.Run("ForOneScope", func(t *testing.T) {
		placed := func(query string) []string {
			set := map[string]bool{}
			for _, f := range files(goTree(t, "ot-scope", query)) {
				if f["kind"] == "topic" {
					for _, o := range f["observations"].([]any) {
						set[strings.Fields(o.(map[string]any)["text"].(string))[0]] = true
					}
				}
			}
			return slices.Sorted(maps.Keys(set))
		}
		scoped := goTree(t, "ot-scope", "?tags=team:a&tags_match=any_strict")
		if scoped["observation_count"].(float64) != 8 {
			t.Errorf("scoped count %v", scoped["observation_count"])
		}
		if got := placed("?tags=team:a&tags_match=any_strict"); !slices.Equal(got, []string{"redis", "s3"}) {
			t.Errorf("any_strict: %v", got)
		}
		if got := placed("?tags=team:a&tags=team:b&tags_match=all_strict"); !slices.Equal(got, []string{"s3"}) {
			t.Errorf("all_strict: %v", got)
		}
		groups := url.QueryEscape(`[{"tags": ["team:b"], "match": "any_strict"}, {"not": {"tags": ["team:a"]}}]`)
		if got := placed("?tag_groups=" + groups); !slices.Equal(got, []string{"gpu"}) {
			t.Errorf("tag_groups: %v", got)
		}
	})
}

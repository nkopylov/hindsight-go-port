//go:build integration

package handlers

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// lexVec is a bag-of-words embedding of text: texts that share no word are orthogonal.
func lexVec(text string, dim int) []float64 {
	v := make([]float64, dim)
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(w))
		v[h.Sum32()%uint32(dim)]++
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

// lexEmbeddings is an OpenAI-compatible embeddings endpoint that answers lexVec.
func lexEmbeddings(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data := make([]map[string]any, len(req.Input))
		for i, s := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": lexVec(s, 1536)}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]any{"prompt_tokens": 1, "total_tokens": 1}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

// newLexRig is newWebhookRig with lexEmbeddings as the embeddings provider.
func newLexRig(t *testing.T) *webhookRig {
	t.Helper()
	r, _ := newLexServer(t)
	return r
}

func newLexServer(t *testing.T, extraEnv ...string) (*webhookRig, *Server) {
	t.Helper()
	url := webhookDB(t)
	env := append([]string{"HINDSIGHT_API_DATABASE_URL=" + url, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + lexEmbeddings(t),
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=1536", "HINDSIGHT_API_RERANKER_PROVIDER=rrf",
		"HINDSIGHT_API_LLM_API_KEY=dummy", "HINDSIGHT_API_LLM_BASE_URL=http://127.0.0.1:1/v1"}, extraEnv...)
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	emb, err := embeddings.Open(context.Background(), &cfg.Static, env)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(context.Background(), pool.OptionsFromConfig(&cfg.Static, url, "pages-it"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	s, err := New(Deps{Engine: engine.New(cfg, p, tenantAuth{schema: webhookTenant}, clock.Real{}), Config: cfg,
		Metrics: metrics.New(), Started: clock.MonoNow(), Embeddings: emb})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return &webhookRig{t: t, pool: p, base: srv.URL}, s
}

type kbSeed struct {
	bank                                            string
	runbooks, policies, sub, orders, billing, loose string
	ordersMM, billingMM, looseMM                    string
}

// newKBRig is upstream test_pages.py's kb_bank: folders, a nested folder and three pages with
// content and lexical embeddings.
func newKBRig(t *testing.T) (*webhookRig, kbSeed) {
	t.Helper()
	r := newLexRig(t)
	s := kbSeed{bank: newBankID("l4p")}
	base := "/v1/default/banks/" + s.bank + "/pages"
	folder := func(name string, parent any) string {
		st, body := r.do("POST", base+"/folders", map[string]any{"name": name, "parent_id": parent})
		if st != 201 {
			t.Fatalf("folder %s: %d %v", name, st, body)
		}
		return body["id"].(string)
	}
	mm := fq.TableExplicit("mental_models", webhookTenant)
	page := func(name, question, content string, parent any, tagList []string) (string, string) {
		st, body := r.do("POST", base, map[string]any{"name": name, "source_query": question, "parent_id": parent, "tags": tagList})
		if st != 201 {
			t.Fatalf("page %s: %d %v", name, st, body)
		}
		mmID := body["mental_model_id"].(string)
		r.exec("UPDATE "+mm+" SET content = $3, embedding = $4::vector WHERE bank_id = $1 AND id = $2",
			s.bank, mmID, content, pyfmt.ReprFloatList(lexVec(name+"\n\n"+content, 1536)))
		return body["page_id"].(string), mmID
	}
	s.runbooks = folder("Runbooks", nil)
	s.policies = folder("Policies", nil)
	s.sub = folder("Sub", s.runbooks)
	s.orders, s.ordersMM = page("Orders", "What are the order facts?", "# Orders\n\nOne row per order.", s.runbooks,
		[]string{"type:runbook", "sales", "revenue"})
	s.billing, s.billingMM = page("Billing", "What is the billing policy?", "# Billing\n\nNet-30.", s.policies,
		[]string{"type:policy", "revenue"})
	s.loose, s.looseMM = page("Loose", "A root page.", "# Loose\n\nNo folder, no tags.", nil, []string{})
	return r, s
}

func searchResults(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	l, _ := body["results"].([]any)
	out := make([]map[string]any, len(l))
	for i, x := range l {
		out[i] = x.(map[string]any)
	}
	return out
}

func scoreOf(hit map[string]any, k string) any { return hit["scores"].(map[string]any)[k] }

// Upstream test_pages.py::TestSearchMinScores (e06ec7614).
func TestPageSearchMinScores(t *testing.T) {
	r, s := newKBRig(t)
	const related, unrelated = "billing net-30", "volcanic eruptions on distant moons"
	search := func(q string, minScores any, path string) (int, map[string]any) {
		v := url.Values{"q": {q}, "limit": {"10"}}
		if minScores != nil {
			b, _ := json.Marshal(minScores)
			v.Set("min_scores", string(b))
		}
		return r.do("GET", "/v1/default/banks/"+s.bank+"/"+path+"/search?"+v.Encode(), nil)
	}
	results := func(q string, minScores any, path string) []map[string]any {
		t.Helper()
		st, body := search(q, minScores, path)
		if st != 200 {
			t.Fatalf("search %q %v: %d %v", q, minScores, st, body)
		}
		return searchResults(t, body)
	}
	bestSemantic := func(hits []map[string]any) float64 {
		best := math.Inf(-1)
		for _, h := range hits {
			if v, ok := scoreOf(h, "semantic").(float64); ok {
				best = max(best, v)
			}
		}
		return best
	}
	semanticFloor := func() float64 {
		rel, unrel := bestSemantic(results(related, nil, "pages")), bestSemantic(results(unrelated, nil, "pages"))
		if rel <= unrel {
			t.Fatalf("related %v not above unrelated %v", rel, unrel)
		}
		return (rel + unrel) / 2
	}

	t.Run("test_unset_returns_every_page_with_per_arm_scores", func(t *testing.T) {
		hits := results(unrelated, nil, "pages")
		if len(hits) != 3 {
			t.Fatalf("%d hits", len(hits))
		}
		for _, h := range hits {
			sc := h["scores"].(map[string]any)
			if len(sc) != 3 || sc["semantic"] == nil || sc["keyword"] != nil {
				t.Errorf("scores %v", sc)
			}
			if _, ok := sc["final"]; !ok {
				t.Errorf("no final in %v", sc)
			}
		}
		found := false
		for _, h := range results(related, nil, "pages") {
			if k, ok := scoreOf(h, "keyword").(float64); ok && k > 0 {
				found = true
			}
		}
		if !found {
			t.Error("no keyword score on the related query")
		}
	})
	for _, path := range []string{"pages", "mental-models"} {
		t.Run("test_semantic_floor_drops_unrelated_and_keeps_related/"+path, func(t *testing.T) {
			floor := semanticFloor()
			st, body := search(unrelated, map[string]any{"semantic": floor}, path)
			if st != 200 || len(searchResults(t, body)) != 0 || body["total"] != 0.0 {
				t.Fatalf("unrelated: %d %v", st, body)
			}
			hits := results(related, map[string]any{"semantic": floor}, path)
			if len(hits) == 0 || hits[0]["name"] != "Billing" {
				t.Fatalf("related: %v", hits)
			}
			for _, h := range hits {
				if v, ok := scoreOf(h, "semantic").(float64); ok && v < floor {
					t.Errorf("semantic %v below floor %v", v, floor)
				}
			}
		})
	}
	t.Run("test_keyword_floor_prunes_only_the_keyword_arm", func(t *testing.T) {
		plain := results(related, nil, "pages")
		hits := results(related, map[string]any{"keyword": 1e9}, "pages")
		ids := map[any]bool{}
		for _, h := range plain {
			ids[h["id"]] = true
		}
		if len(hits) != len(plain) {
			t.Fatalf("%d hits, want %d", len(hits), len(plain))
		}
		for _, h := range hits {
			if scoreOf(h, "keyword") != nil || scoreOf(h, "semantic") == nil || !ids[h["id"]] {
				t.Errorf("hit %v", h)
			}
		}
	})
	for _, path := range []string{"pages", "mental-models"} {
		for _, floors := range []map[string]any{{"reranker": 0.1}, {"final": 0.1}, {"semantic": 0.1, "final": 0.1}} {
			t.Run("test_reranker_and_final_floors_are_400/"+path, func(t *testing.T) {
				st, body := search(related, floors, path)
				if detail, _ := body["detail"].(string); st != 400 || !strings.Contains(detail, "only min_scores.semantic and min_scores.keyword") {
					t.Errorf("%v: %d %v", floors, st, body)
				}
			})
		}
	}
	t.Run("test_malformed_min_scores_is_400", func(t *testing.T) {
		st, body := r.do("GET", "/v1/default/banks/"+s.bank+"/pages/search?q=billing&min_scores=%7Bnope", nil)
		want := "Invalid min_scores: [{'type': 'json_invalid', 'loc': (), 'msg': 'Invalid JSON: key must be a string at " +
			"line 1 column 2', 'input': '{nope', 'ctx': {'error': 'key must be a string at line 1 column 2'}}]"
		if st != 400 || body["detail"] != want {
			t.Errorf("%d %v", st, body)
		}
	})
	t.Run("field_error_is_pydantic_repr", func(t *testing.T) {
		st, body := search(related, map[string]any{"semantic": "x", "keyword": map[string]any{}}, "pages")
		want := "Invalid min_scores: [{'type': 'float_parsing', 'loc': ('semantic',), 'msg': 'Input should be a valid number, " +
			"unable to parse string as a number', 'input': 'x'}, {'type': 'float_type', 'loc': ('keyword',), " +
			"'msg': 'Input should be a valid number', 'input': {}}]"
		if st != 400 || body["detail"] != want {
			t.Errorf("%d %v", st, body)
		}
		st, body = r.do("GET", "/v1/default/banks/"+s.bank+"/pages/search?q=billing&min_scores=5", nil)
		want = "Invalid min_scores: [{'type': 'model_type', 'loc': (), 'msg': 'Input should be an object', 'input': 5, " +
			"'ctx': {'class_name': 'MinScores'}}]"
		if st != 400 || body["detail"] != want {
			t.Errorf("%d %v", st, body)
		}
	})
}

// Upstream test_pages.py::TestMoveRenameDelete conflict tests (5184b14b5).
func TestPageRenameOntoTakenNameIsConflict(t *testing.T) {
	r, s := newKBRig(t)
	nodes := "/v1/default/banks/" + s.bank + "/pages/nodes/"
	t.Run("test_move_onto_a_taken_page_name_is_a_conflict", func(t *testing.T) {
		st, body := r.do("PATCH", nodes+s.loose, map[string]any{"name": "ORDERS", "parent_id": s.runbooks})
		if detail, _ := body["detail"].(string); st != 409 || !strings.Contains(detail, "ORDERS") {
			t.Fatalf("%d %v", st, body)
		}
		_, tree := r.do("GET", "/v1/default/banks/"+s.bank+"/pages/tree", nil)
		for _, root := range tree["roots"].([]any) {
			n := root.(map[string]any)
			if n["id"] == s.loose {
				if n["name"] != "Loose" || n["parent_id"] != nil {
					t.Errorf("node changed: %v", n)
				}
				return
			}
		}
		t.Error("Loose is no longer a root")
	})
	t.Run("test_rename_onto_a_taken_page_name_is_a_conflict", func(t *testing.T) {
		if st, body := r.do("POST", "/v1/default/banks/"+s.bank+"/pages",
			map[string]any{"name": "Refunds", "source_query": "Refund policy?", "parent_id": s.policies}); st != 201 {
			t.Fatalf("create: %d %v", st, body)
		}
		if st, body := r.do("PATCH", nodes+s.billing, map[string]any{"name": "refunds"}); st != 409 {
			t.Errorf("%d %v", st, body)
		}
	})
}

// Upstream test_pages.py::TestTree::test_detail_basic_skips_the_staleness_check (3e2fd7cfd).
func TestDetailBasicSkipsStaleness(t *testing.T) {
	r, s := newKBRig(t)
	r.exec("INSERT INTO "+fq.StoreTableExplicit("memory_units", webhookTenant)+" (id, bank_id, text, fact_type, tags, created_at) "+
		"VALUES (gen_random_uuid(), $1, $2, 'observation', $3::varchar[], now())",
		s.bank, "An observation written after the pages were built.", []string{})
	base := "/v1/default/banks/" + s.bank
	root := func(body map[string]any, name string) map[string]any {
		for _, x := range body["roots"].([]any) {
			if n := x.(map[string]any); n["name"] == name {
				return n
			}
		}
		t.Fatalf("no root %s in %v", name, body)
		return nil
	}
	st, tree := r.do("GET", base+"/pages/tree?detail=basic", nil)
	if st != 200 {
		t.Fatalf("tree: %d %v", st, tree)
	}
	loose := root(tree, "Loose")
	if loose["is_stale"] != nil {
		t.Errorf("basic tree is_stale %v", loose["is_stale"])
	}
	mmID := loose["mental_model_id"].(string)
	st, listed := r.do("GET", base+"/mental-models?detail=basic", nil)
	if st != 200 {
		t.Fatalf("list: %d %v", st, listed)
	}
	for _, m := range items(listed) {
		if m["is_stale"] != nil {
			t.Errorf("basic list is_stale on %v", m["id"])
		}
	}
	st, one := r.do("GET", base+"/mental-models/"+mmID+"?detail=basic", nil)
	if st != 200 || one["id"] != mmID || one["is_stale"] != nil {
		t.Errorf("get basic: %d %v", st, one)
	}

	_, tree = r.do("GET", base+"/pages/tree", nil)
	if root(tree, "Loose")["is_stale"] != true {
		t.Errorf("default tree: %v", root(tree, "Loose"))
	}
	_, listed = r.do("GET", base+"/mental-models", nil)
	for _, m := range items(listed) {
		if m["id"] == mmID && m["is_stale"] != true {
			t.Errorf("default list: %v", m)
		}
	}
}

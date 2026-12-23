package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/reranker"
)

func (f *fixture) search(t *testing.T, bankID string, req SearchRequest, trace *SearchTrace) ([]*ResultItem, error) {
	t.Helper()
	if req.MaxTokens == 0 {
		req.MaxTokens = 1_000_000
	}
	if req.Budget == "" {
		req.Budget = "low"
	}
	return f.Search(t.Context(), &engine.RequestContext{}, bankID, req, trace)
}

func textHits(texts ...string) []kb.SearchHit {
	out := make([]kb.SearchHit, len(texts))
	for i, text := range texts {
		out[i] = kb.SearchHit{Document: kb.Document{ID: fmt.Sprintf("d%d", i)}, Score: 1 / float64(i+1),
			Passage: kb.Passage{Modality: kb.Text, Text: &text}}
	}
	return out
}

func nearbyOf(found []kb.SearchHit) map[kb.PassageRef]kb.Passage {
	out := map[kb.PassageRef]kb.Passage{}
	for i := range found {
		out[refOf(&found[i])] = found[i].Passage
	}
	return out
}

func viewsOf(things, views int) []kb.SearchHit {
	var out []kb.SearchHit
	for n := range things * views {
		out = append(out, kb.SearchHit{Document: kb.Document{ID: "d"},
			Passage: kb.Passage{Index: n, Modality: kb.Image, ViewOf: ptr(fmt.Sprintf("t%d", n/views))}})
	}
	return out
}

func wantStatus(t *testing.T, err error, status int, part string) {
	t.Helper()
	var refused *Error
	if !errors.As(err, &refused) || refused.Status != status || !strings.Contains(refused.Msg, part) {
		t.Errorf("error %v, want %d %q", err, status, part)
	}
}

func TestSearchShortOfThingsAsksOnceMore(t *testing.T) {
	for _, c := range []struct {
		name  string
		hits  []kb.SearchHit
		asked []int
		found int
	}{
		{"four views each", viewsOf(100, 4), []int{50, 193}, 49},
		{"one thing fills the depth", viewsOf(1, 5000), []int{50, 800}, 1},
		{"no views", textHits(strings.Fields(strings.Repeat("word ", 80))...), []int{50}, 50},
		{"fewer hits than the depth", viewsOf(4, 4), []int{50}, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.store.hits, f.store.nearby = c.hits, nearbyOf(c.hits)
			items, err := f.search(t, "kb", SearchRequest{Query: ptr("red")}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var asked []int
			for _, q := range f.store.searches {
				asked = append(asked, q.TopK)
			}
			if !slices.Equal(asked, c.asked) || len(items) != c.found {
				t.Errorf("asked %v for %d results, want %v and %d", asked, len(items), c.asked, c.found)
			}
		})
	}
}

func TestSearchBudgetSetsItsDepth(t *testing.T) {
	for budget, depth := range map[string]int{"low": 50, "mid": 200, "high": 500} {
		f := newFixture(t)
		if _, err := f.search(t, "kb", SearchRequest{Query: ptr("red"), Budget: budget}, nil); err != nil {
			t.Fatal(err)
		}
		if q := f.store.searches[0]; q.TopK != depth || q.Around != 4 || q.TextWeight != 0.7 {
			t.Errorf("%s: %+v", budget, q)
		}
	}
}

func TestSearchRefusals(t *testing.T) {
	f := newFixture(t)
	_, err := f.search(t, "kb", SearchRequest{Query: ptr(" \n")}, nil)
	wantStatus(t, err, 400, "search needs a query, a query_image or a query_video")
	f.embedder.modalities = []kb.Modality{kb.Text}
	_, err = f.search(t, "kb", SearchRequest{QueryVideo: []byte("v")}, nil)
	wantStatus(t, err, 415, "this embedder has no video")
	f.store.missing = true
	_, err = f.search(t, "gone", SearchRequest{Query: ptr("x")}, nil)
	wantStatus(t, err, 404, "knowledge bank 'gone' not found")
}

func TestRerankIsAskedForOrConfigured(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		server  bool
		request *bool
		want    int
	}{{true, nil, 1}, {true, &no, 0}, {false, nil, 0}, {false, &yes, 1}} {
		f := newFixture(t)
		f.cfg.KBEnableReranking = c.server
		f.store.hits = textHits("one", "two", "three")
		f.store.nearby = nearbyOf(f.store.hits)
		calls := 0
		f.Reranker = scoresFunc(func(q reranker.Item, documents []reranker.Item) ([]float64, error) {
			calls++
			return []float64{0, 0.5, 1}, nil
		})
		trace := &SearchTrace{}
		items, err := f.search(t, "kb", SearchRequest{Query: ptr(" red "), EnableReranking: c.request}, trace)
		if err != nil {
			t.Fatal(err)
		}
		if calls != c.want || f.store.searches[0].Around != []int{4, judgeSpan}[c.want] {
			t.Errorf("%+v: %d calls, around %d", c, calls, f.store.searches[0].Around)
		}
		if first := *items[0].Context; first != []string{"one", "three"}[c.want] {
			t.Errorf("%+v: first %q", c, first)
		}
		var phases []string
		for _, p := range trace.Phases {
			phases = append(phases, p.Name)
		}
		slices.Sort(phases)
		if !slices.Equal(phases, []string{"context", "embed", "open_bank", "rerank", "store.search"}) {
			t.Errorf("phases %v", phases)
		}
	}
}

func TestFailingRerankerIsReportedAsItself(t *testing.T) {
	f := newFixture(t)
	f.store.hits = textHits("one", "two")
	f.store.nearby = nearbyOf(f.store.hits)
	f.Reranker = scoresFunc(func(reranker.Item, []reranker.Item) ([]float64, error) {
		return nil, &reranker.UnavailableError{Err: errors.New("400: bad request")}
	})
	_, err := f.search(t, "kb", SearchRequest{Query: ptr("guide")}, nil)
	wantStatus(t, err, 503, "knowledge reranker unavailable: 400: bad request")
}

func TestLinkedDocumentsAreTakenInTurn(t *testing.T) {
	f := newFixture(t, "HINDSIGHT_API_REFLECT_KB_SEARCH_BUDGET=high")
	f.store.hits = append(textHits("one", "two"), kb.SearchHit{Document: kb.Document{ID: "pic"}, Passage: kb.Passage{Modality: kb.Image}})
	f.store.nearby = nearbyOf(f.store.hits[:2])
	rc := &engine.RequestContext{}
	got := f.DocumentsForMemoryBank(t.Context(), rc, "mem", []string{"a", "mem", "b"}, "red", 1+1+1+1+mediaHitTokens, kb.Filters{})
	var names []string
	for _, h := range got {
		names = append(names, h.BankID+"/"+h.Item.Hit.Document.ID)
	}
	if want := []string{"a/d0", "b/d0", "a/d1", "b/d1", "a/pic"}; !slices.Equal(names, want) {
		t.Errorf("hits %v, want %v", names, want)
	}
	if f.store.searches[0].TopK != 500 {
		t.Errorf("depth %d", f.store.searches[0].TopK)
	}
	if got := f.DocumentsForMemoryBank(t.Context(), rc, "mem", []string{"mem"}, "red", 100, kb.Filters{}); got != nil {
		t.Errorf("no linked bank: %v", got)
	}
	f.store.missing = true
	if got := f.DocumentsForMemoryBank(t.Context(), rc, "mem", []string{"a"}, "red", 100, kb.Filters{}); got == nil || len(got) != 0 {
		t.Errorf("a failing bank: %v", got)
	}
}

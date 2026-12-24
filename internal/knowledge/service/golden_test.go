package service

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/jpeg"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/reranker"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

type goldenSearch struct {
	Documents []struct {
		ID       string      `json:"id"`
		Filename *string     `json:"filename"`
		Modality kb.Modality `json:"modality"`
		Passages []struct {
			Text    *string `json:"text"`
			ViewOf  *string `json:"view_of"`
			Missing bool    `json:"missing"`
		} `json:"passages"`
	} `json:"documents"`
	Ranked    [][2]any `json:"ranked"`
	MaxTokens int      `json:"max_tokens"`
	Depth     int      `json:"depth"`
	Judged    []string `json:"judged"`
	Titled    []string `json:"titled"`
	Fusion    []string `json:"fusion"`
	Things    int      `json:"things"`
	First     []int    `json:"first"`
	Items     []any    `json:"items"`
	Used      int      `json:"used"`
	Outcomes  []any    `json:"outcomes"`
	Steps     []any    `json:"steps"`
}

type golden struct {
	Titles []struct {
		ID       string  `json:"id"`
		Filename *string `json:"filename"`
		Title    *string `json:"title"`
	} `json:"titles"`
	Openings []struct{ Text, Title string } `json:"openings"`
	Tags     []struct{ Tags, Embedded []string }
	Orders   []struct {
		Head      []int        `json:"head"`
		Scores    [][2]float64 `json:"scores"`
		Documents []string     `json:"documents"`
		Order     []int        `json:"order"`
	} `json:"orders"`
	Fitting []struct {
		Costs   []int
		Window  int
		Fitting int
	} `json:"fitting"`
	Searches []goldenSearch `json:"searches"`
	Hashes   []struct {
		Kind  Kind
		Bands bool
		Data  string
		Hash  string
	} `json:"hashes"`
	Children []struct {
		Sizes    []int64
		Budget   int
		Children []int
	} `json:"children"`
	ContentTokens []struct {
		ContentType string `json:"content_type"`
		Data        string
		Tokens      int
	} `json:"content_tokens"`
	Plans []struct {
		Modalities  []kb.Modality `json:"modalities"`
		MediaType   kb.MediaType  `json:"media_type"`
		Title       *string       `json:"title"`
		ImageTokens *int          `json:"image_tokens"`
		Draft       struct {
			Modality   kb.Modality `json:"modality"`
			Text       *string     `json:"text"`
			Data       *string     `json:"data"`
			MIME       string      `json:"mime"`
			Page       *int        `json:"page"`
			Bands      []string    `json:"bands"`
			EmbedText  *string     `json:"embed_text"`
			WindowText *string     `json:"window_text"`
		} `json:"draft"`
		Plan []any `json:"plan"`
	} `json:"plans"`
	Reranks []struct {
		MaxTokens   int     `json:"max_tokens"`
		Images      bool    `json:"images"`
		QueryImages bool    `json:"query_images"`
		Query       *string `json:"query"`
		QueryImage  string  `json:"query_image"`
		QueryVideo  bool    `json:"query_video"`
		Budget      string  `json:"budget"`
		Hits        []struct {
			Document string      `json:"document"`
			Filename *string     `json:"filename"`
			Index    int         `json:"index"`
			Modality kb.Modality `json:"modality"`
			Text     *string     `json:"text"`
			MediaKey *string     `json:"media_key"`
		} `json:"hits"`
		SentQuery any   `json:"sent_query"`
		Sent      any   `json:"sent"`
		Order     []int `json:"order"`
	} `json:"reranks"`
}

func readGolden(t *testing.T) *golden {
	t.Helper()
	raw, err := os.ReadFile("../../../testdata/knowledge/service.json")
	if err != nil {
		t.Fatalf("%v; run tools/goldens/knowledge_service.py", err)
	}
	g := &golden{}
	if err := json.Unmarshal(raw, g); err != nil {
		t.Fatal(err)
	}
	return g
}

func encoding(t *testing.T) *tokenizer.Encoding {
	t.Helper()
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func equal(t *testing.T, what string, i int, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s %d:\n got %v\nwant %v", what, i, got, want)
	}
}

// plain is v as encoding/json reads it back.
func plain(t *testing.T, v any) any {
	t.Helper()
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

func TestGoldenNamesAndSizes(t *testing.T) {
	g := readGolden(t)
	for i, c := range g.Titles {
		equal(t, "title "+deref(c.Filename), i, plain(t, titleHint(&kb.Document{ID: c.ID, Filename: c.Filename})), plain(t, c.Title))
	}
	for i, c := range g.Openings {
		equal(t, "opening", i, openingTitle(c.Text), c.Title)
	}
	exclude, err := wholeTag("(?i)user:.*|secret")
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range g.Tags {
		equal(t, "tags", i, embeddedTags(c.Tags, exclude), c.Embedded)
	}
	for i, c := range g.Children {
		var todo []work
		for _, n := range c.Sizes {
			todo = append(todo, work{size: n})
		}
		got := []int{}
		for _, child := range children(todo, c.Budget) {
			got = append(got, len(child))
		}
		equal(t, "children", i, got, c.Children)
	}
	enc := encoding(t)
	for i, c := range g.ContentTokens {
		data, _ := hex.DecodeString(c.Data)
		equal(t, "content tokens", i, contentTokens(&Item{Data: data, ContentType: c.ContentType}, enc), c.Tokens)
	}
}

func TestGoldenContentHash(t *testing.T) {
	s := &Service{cfg: &config.StaticConfig{KBPdfTextWeight: 0.7}, embedder: &fakeEmbedder{}}
	for i, c := range readGolden(t).Hashes {
		data, _ := hex.DecodeString(c.Data)
		got, err := s.contentHash(t.Context(), entry{item: &Item{Data: data}, kind: c.Kind}, kb.Settings{
			TextPassageTokens: 512, PDFPagePixels: 1536, PDFBands: c.Bands, ImageTokens: 280, AudioWindowSeconds: 30,
			VideoWindowSeconds: 20, MediaOverlapSeconds: 5,
		})
		if err != nil {
			t.Fatal(err)
		}
		equal(t, "hash", i, got, c.Hash)
	}
}

func TestGoldenRerankOrder(t *testing.T) {
	g := readGolden(t)
	for i, c := range g.Orders {
		scores := map[int]float64{}
		for _, p := range c.Scores {
			scores[int(p[0])] = p[1]
		}
		equal(t, "order", i, rerankedOrder(c.Head, scores, c.Documents), c.Order)
	}
	for i, c := range g.Fitting {
		equal(t, "fitting", i, fitting(c.Costs, c.Window), c.Fitting)
	}
}

func TestGoldenBudget(t *testing.T) {
	enc := encoding(t)
	s := &Service{cfg: &config.StaticConfig{TokenizerEncoding: "o200k_base"}}
	for i, c := range readGolden(t).Searches {
		var found []kb.SearchHit
		nearby := map[kb.PassageRef]kb.Passage{}
		for _, r := range c.Ranked {
			for _, d := range c.Documents {
				if d.ID == r[0] {
					n := int(r[1].(float64))
					p := d.Passages[n]
					found = append(found, kb.SearchHit{Document: kb.Document{ID: d.ID, Filename: d.Filename},
						Passage: kb.Passage{Index: n, Modality: d.Modality, Text: p.Text, ViewOf: p.ViewOf}})
				}
			}
		}
		for _, d := range c.Documents {
			for n, p := range d.Passages {
				if d.Modality == kb.Text && !p.Missing {
					nearby[kb.PassageRef{DocumentID: d.ID, Index: n}] = kb.Passage{Index: n, Modality: d.Modality, Text: p.Text}
				}
			}
		}
		ranked, rank := hits{}, map[*kb.SearchHit]int{}
		for n := range found {
			ranked = append(ranked, &found[n])
			rank[&found[n]] = n
		}
		judged := judgedTexts(ranked, nearby, enc)
		equal(t, "judged", i, judged, c.Judged)
		for n, h := range ranked {
			equal(t, "titled", i, titled(h, judged[n]), c.Titled[n])
			equal(t, "fusion", i, fusionDocument(h), c.Fusion[n])
		}
		equal(t, "things", i, thingCount(found), c.Things)
		first := []int{}
		for _, h := range firstThings(found, c.Depth) {
			first = append(first, rank[h])
		}
		equal(t, "first things", i, first, c.First)

		trace := &SearchTrace{}
		items, _, err := s.withinBudget(ranked, nearby, c.MaxTokens, trace)
		if err != nil {
			t.Fatal(err)
		}
		into := func(h *kb.SearchHit) any {
			if h == nil {
				return nil
			}
			return rank[h]
		}
		gotItems, outcomes, steps := []any{}, []any{}, []any{}
		for _, item := range items {
			if item.Context == nil {
				gotItems = append(gotItems, []any{rank[item.Hit], nil, nil, nil})
				continue
			}
			gotItems = append(gotItems, []any{rank[item.Hit], *item.Context, item.ContextFirst, item.ContextLast})
		}
		for _, h := range trace.Hits {
			outcomes = append(outcomes, []any{h.Outcome, into(h.MergedInto)})
		}
		for _, x := range trace.BudgetSteps {
			steps = append(steps, []any{x.Action, rank[x.Hit], x.First, x.Last, x.Tokens, x.Total, into(x.Into)})
		}
		equal(t, "items", i, plain(t, gotItems), any(c.Items))
		equal(t, "used", i, trace.TokensUsed, c.Used)
		equal(t, "outcomes", i, plain(t, outcomes), any(c.Outcomes))
		equal(t, "steps", i, plain(t, steps), any(c.Steps))
	}
}

func TestGoldenVectorsToEmbed(t *testing.T) {
	exclude, err := wholeTag("(?i)user:.*|secret")
	if err != nil {
		t.Fatal(err)
	}
	functions := fakeMedia()
	functions.Sentences = func(_ *tokenizer.Encoding, text string) []string {
		return slices.DeleteFunc(strings.Split(text, "."), func(s string) bool { return s == "" })
	}
	for i, c := range readGolden(t).Plans {
		b := &batch{s: &Service{Deps: Deps{Media: functions}}, embedder: &fakeEmbedder{modalities: c.Modalities}, imageTokens: c.ImageTokens, excludeTags: exclude}
		d := &kb.Draft{Modality: c.Draft.Modality, Text: c.Draft.Text, MIME: c.Draft.MIME, Page: c.Draft.Page,
			EmbedText: c.Draft.EmbedText, WindowText: c.Draft.WindowText}
		if c.Draft.Data != nil {
			d.Data = []byte(*c.Draft.Data)
		}
		for _, band := range c.Draft.Bands {
			d.Bands = append(d.Bands, []byte(band))
		}
		got := []any{}
		for _, e := range b.vectorsToEmbed(d, &kb.Document{MediaType: c.MediaType, Tags: []string{"x", "secret"}}, c.Title) {
			in := e.input
			got = append(got, []any{e.role, e.n, in.Modality, in.Text, string(in.Data), in.MIME, in.Title, append([]string{}, in.Tags...), in.ImageTokens})
		}
		equal(t, "plan", i, plain(t, got), any(c.Plan))
	}
}

func jpegOf(t *testing.T, width, height int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestGoldenReranked(t *testing.T) {
	pictures := map[string][]byte{"big": jpegOf(t, 300, 300), "small": jpegOf(t, 64, 64)}
	shown := func(in reranker.Item) map[string]any {
		out := map[string]any{"text": in.Text}
		if in.JPEG != nil {
			out["picture"] = true
		}
		return out
	}
	for i, c := range readGolden(t).Reranks {
		f := newFixture(t)
		f.files.files = pictures
		f.cfg.KBRerankerMaxTokens, f.cfg.KBRerankerImages, f.cfg.KBRerankerQueryImages = c.MaxTokens, c.Images, c.QueryImages
		var query, sent any
		f.Reranker = scoresFunc(func(q reranker.Item, documents []reranker.Item) ([]float64, error) {
			query = shown(q)
			all, scores := []any{}, []float64{}
			for _, d := range documents {
				all = append(all, shown(d))
				scores = append(scores, float64(utf8.RuneCountInString(d.Text)*7919%101)/101)
			}
			sent = all
			return scores, nil
		})
		req := &SearchRequest{Query: c.Query, QueryImage: pictures[c.QueryImage], Budget: c.Budget}
		if c.QueryVideo {
			req.QueryVideo = []byte("v")
		}
		var found hits
		nearby, rank := map[kb.PassageRef]kb.Passage{}, map[*kb.SearchHit]int{}
		for n, x := range c.Hits {
			h := &kb.SearchHit{Document: kb.Document{ID: x.Document, Filename: x.Filename},
				Passage: kb.Passage{Index: x.Index, Modality: x.Modality, Text: x.Text, MediaKey: x.MediaKey}}
			if x.Modality == kb.Text {
				nearby[refOf(h)] = h.Passage
			}
			found = append(found, h)
			rank[h] = n
		}
		got, err := f.reranked(t.Context(), req, found, nearby)
		if err != nil {
			t.Fatal(err)
		}
		var order []int
		for _, h := range got {
			order = append(order, rank[h])
		}
		equal(t, "rerank query", i, plain(t, query), c.SentQuery)
		equal(t, "rerank documents", i, plain(t, sent), c.Sent)
		equal(t, "rerank order", i, order, c.Order)
	}
}

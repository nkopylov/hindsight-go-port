package extract

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/retain/scan"
)

// scanLLM answers the split call with replies in turn, validated as a provider does, and each
// extraction call with one fact.
type scanLLM struct {
	mu      sync.Mutex
	replies []any
	pieces  []string
}

func (s *scanLLM) Call(_ context.Context, r llm.Request) (llm.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Scope == scan.Scope {
		reply := s.replies[0]
		s.replies = s.replies[1:]
		v, err := r.ResponseFormat.(llm.ReplyModel).Validate(reply)
		if err != nil {
			return llm.Result{}, err
		}
		return llm.Result{Content: v, Usage: llm.TokenUsage{InputTokens: 10, OutputTokens: 1, TotalTokens: 11}}, nil
	}
	user := r.Messages[len(r.Messages)-1].Content
	s.pieces = append(s.pieces, user)
	return factsReply(100, fmt.Sprintf("fact %d", len(s.pieces)))()
}

// test_scan_extraction_reads_each_piece_whole_and_maps_its_facts_back (upstream 8c67c156b).
func TestScanExtractionReadsEachPieceWholeAndMapsItsFactsBack(t *testing.T) {
	var lines []string
	for i := range 12 {
		role := "assistant"
		if i%2 == 0 {
			role = "user"
		}
		lines = append(lines, fmt.Sprintf(`{"role": %q, "content": "turn %d"}`, role, i))
	}
	conversation := strings.Join(lines, "\n")
	fake := &scanLLM{replies: []any{omap(), omap("starts", []any{int64(0), int64(6)})}}
	x := &Extractor{LLM: fake, Provider: "fake", Model: "fake-model",
		Settings: settingsForEnv(t, map[string]string{"HINDSIGHT_API_RETAIN_CHUNKING": "scan", "HINDSIGHT_API_RETAIN_CHUNK_SIZE": "100"})}
	res, err := x.FromContents(context.Background(), []Content{{Content: conversation}, {Content: "plain prose"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{strings.Join(lines[:6], "\n"), strings.Join(lines[6:], "\n"), "plain prose"}
	for _, w := range want {
		n := 0
		for _, p := range fake.pieces {
			if strings.Contains(p, w) {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("piece %q reached %d extraction calls, want 1 (calls %d)", w, n, len(fake.pieces))
		}
	}
	if len(fake.pieces) != 3 {
		t.Fatalf("%d extraction calls, want 3", len(fake.pieces))
	}
	var idx [][2]int
	for _, f := range res.Facts {
		idx = append(idx, [2]int{f.ContentIndex, f.ChunkIndex})
	}
	if !reflect.DeepEqual(idx, [][2]int{{0, 0}, {0, 0}, {1, 1}}) {
		t.Fatalf("facts at %v", idx)
	}
	if len(res.Chunks) != 2 || res.Chunks[0].ChunkText != conversation || res.Chunks[0].FactCount != 2 ||
		res.Chunks[1].ChunkText != "plain prose" || res.Chunks[1].FactCount != 1 {
		t.Fatalf("chunks %+v", res.Chunks)
	}
	if got := res.Usage.TotalTokens; got != 3*101+11 {
		t.Fatalf("usage %d", got)
	}
}

// An append's piece shows extraction the earlier turns the relate call picked, also with neighbour
// context off (upstream #7771).
func TestScanAppendShowsTheEarlierTurnsItGoesBackTo(t *testing.T) {
	fake := &relateLLM{turns: []any{int64(0)}}
	x := &Extractor{LLM: fake, Provider: "fake", Model: "fake-model",
		Settings: settingsForEnv(t, map[string]string{"HINDSIGHT_API_RETAIN_CHUNKING": "scan", "HINDSIGHT_API_RETAIN_CHUNK_CONTEXT_TOKENS": "0"})}
	earlier := `{"role": "user", "content": "The oven light is broken."}` + "\n" + `{"role": "user", "content": "Also buy rice."}`
	res, err := x.FromContents(context.Background(), []Content{
		{Content: `{"role": "user", "content": "I fixed the first thing."}`, EarlierText: earlier}})
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.extracted) != 1 || !strings.Contains(fake.extracted[0], "#0 user: The oven light is broken.") ||
		strings.Contains(fake.extracted[0], "buy rice") {
		t.Fatalf("extraction read %q", fake.extracted)
	}
	if got := res.Usage.TotalTokens; got != 101+11 {
		t.Fatalf("usage %d", got)
	}
}

type relateLLM struct {
	turns     []any
	extracted []string
}

func (l *relateLLM) Call(_ context.Context, r llm.Request) (llm.Result, error) {
	if r.Scope == scan.RelateScope {
		v, err := r.ResponseFormat.(llm.ReplyModel).Validate(omap("turns", l.turns))
		return llm.Result{Content: v, Usage: llm.TokenUsage{InputTokens: 10, OutputTokens: 1, TotalTokens: 11}}, err
	}
	l.extracted = append(l.extracted, r.Messages[len(r.Messages)-1].Content)
	return factsReply(100, "fact")()
}

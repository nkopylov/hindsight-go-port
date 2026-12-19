package extract

import (
	"strings"
	"testing"

	prompts "github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// Ports of the deterministic half of test_chunk_neighbour_context.py (40d0a89f7).

func neighbourExtractor(t *testing.T, limit int) *Extractor {
	t.Helper()
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	return &Extractor{Settings: Settings{ChunkContextTokens: limit, Tokens: enc}}
}

func TestNeighboursAreTrimmedToTheSideNextToTheBoundary(t *testing.T) {
	b, a := neighbourExtractor(t, 2).neighbourContext("one two three four", "five six seven eight")
	if b != " three four" || a != "five six" {
		t.Fatalf("got %q, %q", b, a)
	}
}

func TestZeroTurnsTheContextOff(t *testing.T) {
	b, a := neighbourExtractor(t, 0).neighbourContext("abcdefgh", "12345678")
	if b != "" || a != "" {
		t.Fatalf("got %q, %q", b, a)
	}
}

func TestThePromptShowsBothNeighboursAroundTheContent(t *testing.T) {
	msg, err := prompts.BuildUserMessage(prompts.Chunk{Text: "option 1", Index: 1, Total: 3,
		ContextBefore: "Which one? 1) ship 2) wait", ContextAfter: "Shipping."}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	before, content, after := strings.Index(msg, "Which one? 1) ship 2) wait"), strings.Index(msg, "option 1"), strings.Index(msg, "Shipping.")
	if before >= content || content >= after || strings.Count(msg, "CONTEXT ONLY —") != 2 {
		t.Fatalf("message %q", msg)
	}
}

func TestNoNeighboursLeavesThePromptUnchanged(t *testing.T) {
	msg, err := prompts.BuildUserMessage(prompts.Chunk{Text: "option 1", Total: 1}, "", "", false)
	if err != nil || strings.Contains(msg, "CONTEXT ONLY") {
		t.Fatalf("message %q, %v", msg, err)
	}
}

//go:build integration

package runtime_test

// Ports of test_chunk_neighbour_context.py and test_chunk_position_label.py (40d0a89f7, cda8717ea):
// what the extraction prompts of a retain and an append carry.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
)

const chunkQuestion = "Which flat? A) Via Po for 1450 B) Via Nizza for 1250."

func conversation(t *testing.T, messages ...string) string {
	t.Helper()
	turns := make([]map[string]string, len(messages))
	for i, m := range messages {
		turns[i] = map[string]string{"role": "user", "content": m}
	}
	b, err := json.Marshal(turns)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (a *appendEnv) mock() *mock.LLM {
	a.t.Helper()
	m, ok := a.rt.LLM.Impl.(*mock.LLM)
	if !ok {
		a.t.Fatalf("retain LLM is %T", a.rt.LLM.Impl)
	}
	return m
}

func (a *appendEnv) extractionPrompts(seen int) []string {
	var out []string
	for _, c := range a.mock().MockCalls()[seen:] {
		if c.Scope == "retain_extract_facts" {
			out = append(out, c.Messages[len(c.Messages)-1].Content)
		}
	}
	return out
}

// promptFor is the one prompt whose Content, not its context, holds text.
func promptFor(t *testing.T, prompts []string, text string) string {
	t.Helper()
	var matching []string
	for _, p := range prompts {
		_, content, _ := strings.Cut(p, "\nContent:\n")
		content, _, _ = strings.Cut(content, "AFTER THIS CHUNK")
		if strings.Contains(content, text) {
			matching = append(matching, p)
		}
	}
	if len(matching) != 1 {
		t.Fatalf("%d prompts hold %q: %q", len(matching), text, prompts)
	}
	return matching[0]
}

var chunkLabelRE = regexp.MustCompile(`(?m)^Chunk: (\d+/\d+)$`)

func labels(prompts []string) []string {
	var out []string
	for _, p := range prompts {
		if m := chunkLabelRE.FindStringSubmatch(p); m != nil {
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return out
}

func TestChunkNeighbourContextUpstream(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_CHUNK_SIZE=1000", "HINDSIGHT_API_RETAIN_CHUNK_CONTEXT_TOKENS=50")

	t.Run("test_a_retained_chunk_is_extracted_with_the_end_of_the_chunk_before", func(t *testing.T) {
		bankID := a.bank("test_neighbours_one")
		seen := len(a.mock().MockCalls())
		body := conversation(t, strings.Repeat("filler ", 250), chunkQuestion, "the cheaper one")
		if err := a.retain(bankID, item("content", body, "context", "conversation", "document_id", "conv")); err != nil {
			t.Fatal(err)
		}
		p := promptFor(t, a.extractionPrompts(seen), "the cheaper one")
		if !strings.Contains(p, "BEFORE THIS CHUNK") || !strings.Contains(p, chunkQuestion) {
			t.Fatalf("no neighbour before: %q", p)
		}
	})

	t.Run("test_an_appended_reply_is_extracted_with_the_turn_it_answers", func(t *testing.T) {
		bankID := a.bank("test_neighbours_append")
		first := conversation(t, strings.Repeat("filler ", 250), chunkQuestion)
		if err := a.retain(bankID, item("content", first, "context", "conversation", "document_id", "c")); err != nil {
			t.Fatal(err)
		}
		seen := len(a.mock().MockCalls())
		reply := conversation(t, "the cheaper one "+strings.Repeat("ok ", 300))
		if err := a.retain(bankID, item("content", reply, "context", "conversation", "document_id", "c", "update_mode", "append")); err != nil {
			t.Fatal(err)
		}
		p := promptFor(t, a.extractionPrompts(seen), "the cheaper one")
		if !strings.Contains(p, "BEFORE THIS CHUNK") || !strings.Contains(p, chunkQuestion) {
			t.Fatalf("no neighbour before: %q", p)
		}
	})
}

func TestChunkPositionLabelUpstream(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_CHUNK_SIZE=1000")
	turns := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("turn %d ", i) + strings.Repeat("word ", 180)
		}
		return out
	}

	t.Run("test_each_chunk_is_labelled_with_its_place_in_its_document", func(t *testing.T) {
		bankID := a.bank("test_chunk_label")
		seen := len(a.mock().MockCalls())
		if err := a.retain(bankID, item("content", conversation(t, turns(5)...), "document_id", "long"),
			item("content", "Alice moved to Rome.", "document_id", "short")); err != nil {
			t.Fatal(err)
		}
		got := labels(a.extractionPrompts(seen))
		total := len(got) - 1
		want := []string{"1/1"}
		for i := 1; i <= total; i++ {
			want = append(want, fmt.Sprintf("%d/%d", i, total))
		}
		slices.Sort(want)
		if total <= 1 || !slices.Equal(got, want) {
			t.Fatalf("labels %q, want %q", got, want)
		}
	})

	t.Run("test_an_appended_chunk_is_labelled_with_its_place_in_the_document", func(t *testing.T) {
		bankID := a.bank("test_chunk_label_append")
		if err := a.retain(bankID, item("content", conversation(t, turns(4)...), "document_id", "c")); err != nil {
			t.Fatal(err)
		}
		seen := len(a.mock().MockCalls())
		reply := conversation(t, strings.Repeat("reply ", 180))
		if err := a.retain(bankID, item("content", reply, "document_id", "c", "update_mode", "append")); err != nil {
			t.Fatal(err)
		}
		got := labels(a.extractionPrompts(seen))
		if len(got) == 0 {
			t.Fatal("no labels")
		}
		for _, l := range got {
			index, total, _ := strings.Cut(l, "/")
			i, _ := strconv.Atoi(index)
			n, _ := strconv.Atoi(total)
			if i <= 3 || i > n {
				t.Fatalf("labels %q", got)
			}
		}
	})
}

var longerDocumentRE = regexp.MustCompile(`(?m)^Chunk: (\d+) of a longer document$`)

func TestChunkSliceLabelUpstream(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_CHUNK_SIZE=1000", "HINDSIGHT_API_RETAIN_BATCH_TOKENS=600")

	t.Run("test_a_slice_of_an_oversized_document_continues_the_documents_numbering", func(t *testing.T) {
		bankID := a.bank("test_chunk_label_slices")
		seen := len(a.mock().MockCalls())
		turns := make([]string, 8)
		for i := range turns {
			turns[i] = fmt.Sprintf("turn %d ", i) + strings.Repeat("word ", 180)
		}
		if err := a.retain(bankID, item("content", conversation(t, turns...), "document_id", "big")); err != nil {
			t.Fatal(err)
		}
		prompts := a.extractionPrompts(seen)
		var places []int
		for _, p := range prompts {
			if m := longerDocumentRE.FindStringSubmatch(p); m != nil {
				n, _ := strconv.Atoi(m[1])
				places = append(places, n)
			}
		}
		slices.Sort(places)
		if len(places) != len(prompts) || len(places) <= 2 {
			t.Fatalf("places %v of %d prompts", places, len(prompts))
		}
		for i, n := range places {
			if n != i+1 {
				t.Fatalf("places %v", places)
			}
		}
	})
}

//go:build integration

package runtime_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/scan"
)

// A scan bank stores a conversation as one chunk, splits it once and extracts each piece whole,
// also when the retain is over the sub-batch budget; prose on the same bank is cut by size
// (upstream 8c67c156b: test_a_scan_bank_never_slices_a_conversation_into_sub_batches, system story 128).
func TestScanBankKeepsAConversationWholeUpstream(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_CHUNKING=scan", "HINDSIGHT_API_RETAIN_CHUNK_SIZE=500",
		"HINDSIGHT_API_RETAIN_BATCH_TOKENS=300")
	m := a.mock()
	m.ClearMockCalls()
	m.SetResponseCallback(func(msgs []llm.Message, scope string) any {
		if scope == scan.Scope {
			return item("starts", []any{int64(0), int64(6)})
		}
		return mock.BuildFacts(msgs)
	})
	t.Cleanup(m.ClearMockCalls)

	var lines []string
	for i := range 12 {
		lines = append(lines, fmt.Sprintf(`{"role": "user", "content": "Task %d: bed %d gets watered on day %d. %s"}`,
			i/6, i, i, strings.Repeat("More detail. ", 12)))
	}
	conversation := strings.Join(lines, "\n")
	bankID := a.bank("scan-whole")
	if err := a.retain(bankID, item("content", conversation, "document_id", "talk")); err != nil {
		t.Fatal(err)
	}
	if chunks := a.chunkTexts(bankID, "talk"); len(chunks) != 1 || chunks[0] != conversation {
		t.Fatalf("the conversation is stored as %d chunks", len(chunks))
	}
	splits, extracts := 0, 0
	for _, c := range m.MockCalls() {
		switch c.Scope {
		case scan.Scope:
			splits++
		case "retain_extract_facts":
			extracts++
		}
	}
	if splits != 1 || extracts != 2 {
		t.Fatalf("%d split calls and %d extraction calls, want 1 and 2", splits, extracts)
	}

	prose := strings.Repeat("Bob waters the garden every morning. ", 60)
	if err := a.retain(bankID, item("content", prose, "document_id", "prose")); err != nil {
		t.Fatal(err)
	}
	if n := len(a.chunkTexts(bankID, "prose")); n < 2 {
		t.Fatalf("prose on a scan bank is stored as %d chunks, want it cut", n)
	}
}

// Past scan.AppendChunkChars an append's turns start a chunk of their own, and extraction reads only
// that chunk plus the earlier turns the relate call picks
// (test_a_scan_append_reads_only_the_new_turns_once_the_last_chunk_is_full).
func TestScanAppendReadsOnlyTheNewTurnsUpstream(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_CHUNKING=scan")
	m := a.mock()
	reply := func(msgs []llm.Message, scope string) any {
		if scope == scan.RelateScope {
			return item("turns", []any{int64(3)})
		}
		return mock.BuildFacts(msgs)
	}
	m.SetResponseCallback(reply)
	t.Cleanup(m.ClearMockCalls)
	long := func(i int) string { return strings.Repeat(frozenParagraph(i)+" ", 3) }
	turns := func(texts ...string) string {
		var out []any
		for i, s := range texts {
			out = append(out, item("role", []string{"user", "assistant"}[i%2], "content", s))
		}
		return dumps(t, out)
	}
	bankID := a.bank("scan-append")
	const doc = "chat"
	if err := a.retain(bankID, pipeline.Item(item("content", turns(long(0), long(1), long(2), long(3)), "document_id", doc,
		"event_date", seedDate))); err != nil {
		t.Fatal(err)
	}
	stored := a.chunkTexts(bankID, doc)
	if len(stored) != 1 || len(stored[0]) <= scan.AppendChunkChars {
		t.Fatalf("%d chunks stored", len(stored))
	}
	before := a.units(bankID, doc)
	if len(before) == 0 {
		t.Fatal("no facts before the append")
	}
	for n, text := range []string{"First appended turn.", "Second appended turn."} {
		m.ClearMockCalls()
		m.SetResponseCallback(reply)
		if err := a.appendTurn(bankID, doc, turns(text)); err != nil {
			t.Fatal(err)
		}
		after := a.chunkTexts(bankID, doc)
		if len(after) != 2 || after[0] != stored[0] || !strings.Contains(after[1], "First appended turn.") || !strings.Contains(after[1], text) {
			t.Fatalf("append %d stored %d chunks, the last %q", n+1, len(after), after[len(after)-1])
		}
		relates, extracts := 0, 0
		for _, c := range m.MockCalls() {
			user := c.Messages[len(c.Messages)-1].Content
			switch c.Scope {
			case scan.RelateScope:
				relates++
				if !strings.Contains(user, "Topic 0 fact 0") {
					t.Fatalf("append %d: the relate call was not given the earlier turns", n+1)
				}
			case "retain_extract_facts":
				extracts++
				if strings.Contains(user, "Topic 0 fact 0") || !strings.Contains(user, "#3 assistant: Topic 3 fact 0") {
					t.Fatalf("append %d: extraction read %q", n+1, user)
				}
			}
		}
		if relates != 1 || extracts != 1 {
			t.Fatalf("append %d made %d relate and %d extraction calls", n+1, relates, extracts)
		}
	}
	kept := map[string]bool{}
	for _, u := range a.units(bankID, doc) {
		kept[u.id] = true
	}
	for _, u := range before {
		if !kept[u.id] {
			t.Fatalf("fact %s of the full chunk was replaced", u.id)
		}
	}
}

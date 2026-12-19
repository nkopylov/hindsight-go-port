//go:build integration

package runtime_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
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

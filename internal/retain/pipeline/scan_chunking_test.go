package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

// test_scan_chunking_keeps_a_conversation_whole_and_chunks_prose_as_usual (upstream 8c67c156b).
func TestScanChunkingKeepsAConversationWholeAndChunksProseAsUsual(t *testing.T) {
	var lines []string
	for range 20 {
		lines = append(lines, fmt.Sprintf(`{"role": "user", "content": %q}`, strings.Repeat("word. ", 200)))
	}
	turns, prose := strings.Join(lines, "\n"), strings.Repeat("word. ", 5000)
	x := func(chunking, mode string, batch bool) *extract.Extractor {
		return &extract.Extractor{Settings: extract.Settings{Config: extract.Config{Mode: mode}, ChunkSize: 1000,
			MaxAttachmentsPerChunk: 8, Chunking: chunking, BatchEnabled: batch}}
	}
	if n := len(chunkForDelta(x("scan", "concise", false), turns)); n != 1 {
		t.Fatalf("a conversation on a scan bank: %d chunks", n)
	}
	for _, c := range []struct {
		x    *extract.Extractor
		text string
	}{
		{x("scan", "concise", false), prose},
		{x("fixed", "concise", false), turns},
		{x("scan", "chunks", false), turns},
		{x("scan", "concise", true), turns},
	} {
		if n := len(chunkForDelta(c.x, c.text)); n <= 1 {
			t.Errorf("%+v: %d chunks, want it cut", c.x.Settings.Chunking, n)
		}
	}
}

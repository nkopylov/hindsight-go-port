package pg

import "testing"

func TestSearchVectorExpr(t *testing.T) {
	for _, c := range []struct {
		ext, lang string
		inline    bool
		cols      []string
		want      string
	}{
		{"native", "english", true, []string{"text", "context", "text_signals"},
			"to_tsvector('english'::regconfig, COALESCE(text, '') || ' ' || COALESCE(context, '') || ' ' || COALESCE(text_signals, ''))"},
		{"vchord", "english", true, []string{"text", "", "text_signals"},
			"tokenize(COALESCE(text, '') || ' ' || COALESCE(text_signals, ''), 'llmlingua2')::bm25_catalog.bm25vector"},
		{"native", "english", false, []string{"name", "content"}, ""},
		{"pgroonga", "english", true, []string{"text"}, ""},
	} {
		if got := SearchVectorExpr(c.ext, c.lang, c.inline, c.cols...); got != c.want {
			t.Errorf("SearchVectorExpr(%s, %v) = %q, want %q", c.ext, c.cols, got, c.want)
		}
	}
}

func TestChunkIDOwnedByAnotherBankMessage(t *testing.T) {
	err := &ChunkIDOwnedByAnotherBankError{ChunkIDs: []string{"b_d_0", "b_d_1"}}
	if want := "Chunk id(s) already owned by another bank, refusing to overwrite: ['b_d_0', 'b_d_1']"; err.Error() != want {
		t.Errorf("message %q, want %q", err.Error(), want)
	}
	if err.PyClass() != "ChunkIdOwnedByAnotherBank" {
		t.Errorf("class %q", err.PyClass())
	}
}

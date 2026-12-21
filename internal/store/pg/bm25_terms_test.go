package pg

import (
	"slices"
	"testing"
)

// Ports of the document-frequency ceiling tests in tests/test_bm25_term_selection.py (b46dfa705).
func TestSelectSelectiveTokensDocFreqCeiling(t *testing.T) {
	row := func(ord int, df float64) TermDF { return TermDF{Ord: ord, HasLexeme: true, DF: df} }
	for _, c := range []struct {
		name   string
		tokens []string
		rows   []TermDF
		ceil   float64
		want   []string
	}{
		{"prunes a short query under the cap", []string{"use", "deadline", "recall", "openclaw", "the"},
			[]TermDF{row(1, 0.4), row(2, 0.01), row(3, 0.25), row(4, 0), {Ord: 5}}, 0.05, []string{"deadline", "openclaw"}},
		{"keeps the rarest when all are common", []string{"use", "recall", "hindsight"},
			[]TermDF{row(1, 0.4), row(2, 0.25), row(3, 0.3)}, 0.05, []string{"recall"}},
		{"off under the cap", []string{"use", "recall"}, nil, 1.0, []string{"use", "recall"}},
		{"all tokens when the lookup fails", []string{"use", "recall"}, nil, 0.05, []string{"use", "recall"}},
	} {
		if got := SelectSelectiveTokens(c.tokens, c.rows, 16, c.ceil); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if !NeedsTermSelection([]string{"a"}, 16, 0.5, true) || NeedsTermSelection([]string{"a"}, 16, 1.0, true) {
		t.Error("NeedsTermSelection ignores the ceiling")
	}
}

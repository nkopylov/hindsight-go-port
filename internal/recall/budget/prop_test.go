package budget

import (
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

func TestPropFactBudgetExceededOnlyByOneFact(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 20).Draw(t, "n")
		ids := make([]string, n)
		texts := map[string]string{}
		for i := range ids {
			ids[i] = strconv.Itoa(rapid.IntRange(0, 25).Draw(t, "id"))
			if rapid.IntRange(0, 4).Draw(t, "resolved") > 0 {
				texts[ids[i]] = string(make([]byte, rapid.IntRange(0, 40).Draw(t, "len")))
			}
		}
		maxTokens := rapid.IntRange(-3, 120).Draw(t, "max_tokens")
		s := SelectFactsWithinBudget(ids, texts, maxTokens, func(s string) int { return len(s) })
		if len(s.IDs) > 0 && s.TotalTokens > maxTokens && len(s.IDs) != 1 {
			t.Fatalf("over budget (%d > %d) with %d facts", s.TotalTokens, maxTokens, len(s.IDs))
		}
		sum := 0
		for _, id := range s.IDs {
			sum += len(texts[id])
		}
		if sum != s.TotalTokens {
			t.Fatalf("total %d, selected texts cost %d", s.TotalTokens, sum)
		}
	})
}

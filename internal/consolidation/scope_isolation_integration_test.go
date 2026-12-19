//go:build integration

package consolidation_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
)

// TestObservationSearchMatchesTheScopeExactly ports test_consolidation_scope_isolation.py
// (9965684c9): consolidation's recall finds only observations of exactly its own scope.
func TestObservationSearchMatchesTheScopeExactly(t *testing.T) {
	s := newStack(t)
	scopes := map[string][]string{"app": {"product:app"}, "ios": {"product:app", "platform:ios"}, "untagged": {}}
	for _, tc := range []struct {
		scope    []string
		expected string
	}{{[]string{"product:app"}, "app"}, {[]string{"product:app", "platform:ios"}, "ios"}, {[]string{}, "untagged"}} {
		t.Run(tc.expected, func(t *testing.T) {
			b := s.bank("test-scope-isolation")
			for name, tagList := range scopes {
				text := fmt.Sprintf("The app syncs bookmarks every 120 seconds (%s).", name)
				src := s.insert(b, text, tagList)
				vec, err := s.emb.Embed(context.Background(), []string{text}, embeddings.Document)
				if err != nil {
					t.Fatal(err)
				}
				s.exec(`INSERT INTO `+s.table("memory_units")+` (id, bank_id, text, fact_type, tags, embedding, source_memory_ids, proof_count)
                    VALUES ($1, $2, $3, 'observation', $4, $5::vector, $6::uuid[], 1)`,
					ids.NewUUID().String(), b, text, tagList, pyfmt.ReprFloatList(vec[0]), []string{src})
			}
			settings := pipeline.ConsolidationSettings{RecallBudget: "low", MaxTokens: 512, SourceFactsMaxTokens: -1, SourceFactsMaxTokensPerObservation: -1}
			r, err := s.recall.Recall(context.Background(), pipeline.ConsolidationRequest(s.rc, b, "How often does the app sync bookmarks?", tc.scope, settings, nil))
			if err != nil {
				t.Fatal(err)
			}
			var got [][]string
			for _, o := range r.Facts {
				got = append(got, slices.Sorted(slices.Values(o.Tags)))
			}
			want := [][]string{slices.Sorted(slices.Values(scopes[tc.expected]))}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("found %v, want %v", got, want)
			}
		})
	}
}

package pipeline

import (
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// ConsolidationSettings are the resolved configuration values a consolidation recall reads.
type ConsolidationSettings struct {
	RecallBudget                       string
	MaxTokens                          int
	SourceFactsMaxTokens               int
	SourceFactsMaxTokensPerObservation int
}

// ConsolidationRequest is the recall consolidation runs for one fact: observations only, scoped
// to the fact's tags (all_strict; any when it has none), interleaved without a cross-encoder, with
// the source facts of each observation, on one connection, with the query already embedded.
func ConsolidationRequest(rc *engine.RequestContext, bankID, query string, factTags []string, s ConsolidationSettings,
	queryEmbedding []float64) Request {
	match := tags.Any
	if len(factTags) > 0 {
		match = tags.AllStrict
	}
	return Request{
		RC:                                 rc,
		BankID:                             bankID,
		Query:                              query,
		Budget:                             s.RecallBudget,
		MaxTokens:                          s.MaxTokens,
		FactTypes:                          []string{"observation"},
		PreferObservations:                 new(bool),
		Tags:                               factTags,
		TagsMatch:                          match,
		Reranking:                          Interleave,
		MaxEntityTokens:                    500,
		MaxChunkTokens:                     8192,
		IncludeSourceFacts:                 true,
		MaxSourceFactsTokens:               s.SourceFactsMaxTokens,
		MaxSourceFactsTokensPerObservation: s.SourceFactsMaxTokensPerObservation,
		ConnectionBudget:                   internalConnectionBudget(),
		Quiet:                              true,
		QueryEmbedding:                     queryEmbedding,
	}
}

func internalConnectionBudget() *int {
	n := 1
	return &n
}

// ReflectOptions makes r one of reflect's internal recalls: one connection, no log line.
func ReflectOptions(r Request) Request {
	r.ConnectionBudget = internalConnectionBudget()
	r.Quiet = true
	return r
}

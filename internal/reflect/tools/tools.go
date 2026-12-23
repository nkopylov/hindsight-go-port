// Package tools is the bodies of the reflect agent's retrieval tools: mental model search and
// read, observation search, recall and expand. Each returns the tool result as the pyjson value
// the agent presents and serializes.
package tools

import (
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const (
	// DefaultMentalModelsSearchMaxTokens is the budget for the pages search_mental_models returns whole.
	DefaultMentalModelsSearchMaxTokens = 16000
	// RefreshMentalModelsSearchMaxTokens is the budget a mental-model refresh searches pages with.
	RefreshMentalModelsSearchMaxTokens = 1
	// PageSnippetChars is how many code points of a page a snippet keeps.
	PageSnippetChars = 280
	// EmptyPageNotice stands in for an empty page body in a snippet.
	EmptyPageNotice = "No content yet."
)

// Tools runs the reflect tools against one engine's database and recall.
type Tools struct {
	Names        fq.Names
	Store        *pgstore.Store
	MentalModels *mentalmodels.Service
	Recaller     *pipeline.Service
	Encoding     *tokenizer.Encoding
	Static       *config.StaticConfig
	// Knowledge is searched for the banks a memory bank links; nil without knowledge banks.
	Knowledge *knowledge.Service
}

// PageSnippet is the first PageSnippetChars code points of content, stripped, or EmptyPageNotice.
func PageSnippet(content string) string {
	if s := pyfmt.Strip(pyfmt.Slice(content, 0, PageSnippetChars)); s != "" {
		return s
	}
	return EmptyPageNotice
}

func isoOpt(t *time.Time) any {
	if t == nil {
		return nil
	}
	return pyfmt.Isoformat(t.UTC())
}

func strOpt(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func stringList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

func optStringList(l []string) any {
	if l == nil {
		return nil
	}
	return stringList(l)
}

// stringMetadata is a stored metadata object as the dict[str, str] a recalled fact carries:
// null values dropped, the rest as str().
func stringMetadata(md *pyjson.OrderedMap) any {
	if md == nil {
		return nil
	}
	out := pyjson.NewOrderedMap()
	for k, v := range md.All() {
		switch x := v.(type) {
		case nil:
		case string:
			out.Set(k, x)
		default:
			out.Set(k, pyval.Repr(x))
		}
	}
	return out
}

// memoryFact is the model_dump of a recalled fact without its scores, chunk_id and document_id,
// which every tool drops.
func memoryFact(r *recall.RetrievalResult, entities, sourceFactIDs []string, tags any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("id", r.ID)
	m.Set("text", r.Text)
	m.Set("fact_type", r.FactType)
	m.Set("entities", optStringList(entities))
	m.Set("context", strOpt(r.Context))
	m.Set("occurred_start", isoOpt(r.OccurredStart))
	m.Set("occurred_end", isoOpt(r.OccurredEnd))
	m.Set("mentioned_at", isoOpt(r.MentionedAt))
	m.Set("metadata", stringMetadata(r.Metadata))
	m.Set("tags", tags)
	m.Set("source_fact_ids", optStringList(sourceFactIDs))
	if n := r.ObservationProofCount(); n != nil {
		m.Set("proof_count", *n)
	} else {
		m.Set("proof_count", nil)
	}
	return m
}

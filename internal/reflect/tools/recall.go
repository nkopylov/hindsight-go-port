package tools

import (
	"context"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/present"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// Filter is the reader's scope every retrieval tool applies.
type Filter struct {
	Tags          []string
	TagsMatch     tags.Match
	TagGroups     []tags.Group
	CreatedAfter  *time.Time
	CreatedBefore *time.Time
}

func (f Filter) match() tags.Match {
	if f.TagsMatch == "" {
		return tags.Any
	}
	return f.TagsMatch
}

// ObservationsOptions are search_observations' arguments beside the query.
type ObservationsOptions struct {
	Filter
	MaxTokens            int
	PendingConsolidation int
	// SourceFactsMaxTokens -1 leaves source facts out; 0 includes them under recall's default budget.
	SourceFactsMaxTokens int
	IncludeEntities      bool
}

// DefaultObservationsOptions are the tool's defaults.
func DefaultObservationsOptions() ObservationsOptions {
	return ObservationsOptions{MaxTokens: 5000, SourceFactsMaxTokens: -1, IncludeEntities: true}
}

// RecallOptions are recall's arguments beside the query.
type RecallOptions struct {
	Filter
	MaxTokens        int
	ConnectionBudget int
	MaxChunkTokens   int
	// FactTypes empty recalls world and experience; other types than those two are dropped.
	FactTypes     []string
	IncludeChunks bool
	// IncludeDocuments adds the passages of the knowledge banks the bank links.
	IncludeDocuments bool
	// MaxPictures is how many of those passages' pictures to return.
	MaxPictures int
}

// DefaultRecallOptions are the tool's defaults.
func DefaultRecallOptions() RecallOptions {
	return RecallOptions{MaxTokens: 2048, ConnectionBudget: 1, MaxChunkTokens: 1000, IncludeChunks: true}
}

func internalContext(rc *engine.RequestContext) *engine.RequestContext {
	c := engine.RequestContext{}
	if rc != nil {
		c = *rc
	}
	c.Internal = true
	return &c
}

func baseRequest(rc *engine.RequestContext, bankID, query string, maxTokens int, f Filter) pipeline.Request {
	return pipeline.Request{
		RC: internalContext(rc), BankID: bankID, Query: query, MaxTokens: maxTokens,
		PreferObservations: new(bool), Tags: f.Tags, TagsMatch: f.match(), TagGroups: f.TagGroups,
		CreatedAfter: f.CreatedAfter, CreatedBefore: f.CreatedBefore,
		MaxEntityTokens: 500, MaxChunkTokens: 8192, MaxSourceFactsTokens: 4096, MaxSourceFactsTokensPerObservation: -1,
	}
}

// SearchObservations is search_observations: consolidated observations by recall, with how many
// memories still wait for consolidation.
func (t *Tools) SearchObservations(ctx context.Context, rc *engine.RequestContext, bankID, query string, o ObservationsOptions) (*pyjson.OrderedMap, error) {
	req := baseRequest(rc, bankID, query, o.MaxTokens, o.Filter)
	req.FactTypes = []string{"observation"}
	req.IncludeSourceFacts = o.SourceFactsMaxTokens != -1
	if req.IncludeSourceFacts && o.SourceFactsMaxTokens > 0 {
		req.MaxSourceFactsTokens = o.SourceFactsMaxTokens
	}
	req.IncludeEntities = o.IncludeEntities
	res, err := t.Recaller.Recall(ctx, pipeline.ReflectOptions(req))
	if err != nil {
		return nil, err
	}

	freshness := "stale"
	switch {
	case o.PendingConsolidation == 0:
		freshness = "up_to_date"
	case o.PendingConsolidation < 10:
		freshness = "slightly_stale"
	}
	observations := make([]any, 0, len(res.Facts))
	for _, f := range res.Facts {
		observations = append(observations, trimmed(memoryFact(f.RetrievalResult, f.Entities, f.SourceFactIDs, optStringList(f.Tags))))
	}
	sources := pyjson.NewOrderedMap()
	for _, sf := range res.SourceFacts {
		var tagList any
		if len(sf.Tags) > 0 {
			tagList = stringList(sf.Tags)
		}
		sources.Set(sf.ID, trimmed(memoryFact(sf.RetrievalResult, nil, nil, tagList)))
	}
	out := pyjson.NewOrderedMap()
	out.Set("query", query)
	out.Set("count", len(res.Facts))
	out.Set("observations", observations)
	out.Set("source_facts", sources)
	out.Set("is_stale", o.PendingConsolidation > 0)
	out.Set("freshness", freshness)
	return out, nil
}

func trimmed(m *pyjson.OrderedMap) *pyjson.OrderedMap {
	return present.DropUnreadFields(present.PruneNulls(m))
}

// Recall is recall: raw world and experience facts, with the source chunks they came
// from, each chunk dated by the first returned fact that cites it. The pictures are those of the linked
// documents, which name them.
func (t *Tools) Recall(ctx context.Context, rc *engine.RequestContext, bankID, query string, o RecallOptions) (*pyjson.OrderedMap, []knowledge.Picture, error) {
	requested := o.FactTypes
	if len(requested) == 0 {
		requested = []string{"experience", "world"}
	}
	factTypes := []string{}
	for _, ft := range requested {
		if ft == "world" || ft == "experience" {
			factTypes = append(factTypes, ft)
		}
	}
	req := baseRequest(rc, bankID, query, o.MaxTokens, o.Filter)
	req.FactTypes = factTypes
	req.IncludeEntities = true
	req.IncludeChunks = o.IncludeChunks
	req.MaxChunkTokens = o.MaxChunkTokens
	req = pipeline.ReflectOptions(req)
	budget := o.ConnectionBudget
	req.ConnectionBudget = &budget
	var hits []knowledge.LinkedHit
	if o.IncludeDocuments && t.Knowledge != nil {
		req.Alongside = func(ctx context.Context, query string, cfg *pyjson.OrderedMap) {
			hits = t.linkedDocuments(ctx, rc, bankID, query, cfg, o)
		}
	}
	res, err := t.Recaller.Recall(ctx, req)
	if err != nil {
		return nil, nil, err
	}

	chunkDates := map[string]string{}
	for i := len(res.Facts) - 1; i >= 0; i-- {
		r := res.Facts[i].RetrievalResult
		if r.ChunkID != nil && *r.ChunkID != "" && r.MentionedAt != nil {
			chunkDates[*r.ChunkID] = isoOpt(r.MentionedAt).(string)
		}
	}
	memories := make([]any, 0, len(res.Facts))
	for _, f := range res.Facts {
		memories = append(memories, trimmed(memoryFact(f.RetrievalResult, f.Entities, f.SourceFactIDs, optStringList(f.Tags))))
	}
	chunks := pyjson.NewOrderedMap()
	for _, c := range res.Chunks {
		m := pyjson.NewOrderedMap()
		m.Set("chunk_text", c.Text)
		m.Set("chunk_index", c.Index)
		m.Set("truncated", c.Truncated)
		if d, ok := chunkDates[c.ID]; ok {
			m.Set("mentioned_at", d)
		} else {
			m.Set("mentioned_at", nil)
		}
		chunks.Set(c.ID, present.PruneNulls(m))
	}
	out := pyjson.NewOrderedMap()
	var pictures []knowledge.Picture
	if len(hits) > 0 {
		pictures = t.setDocuments(ctx, rc, out, hits, o.MaxPictures)
	}
	out.Set("query", query)
	out.Set("memories", memories)
	out.Set("chunks", chunks)
	return out, pictures, nil
}

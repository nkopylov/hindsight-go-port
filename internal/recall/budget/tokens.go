package budget

import "github.com/nkopylov/hindsight-go-port/internal/recall"

// FactSelection is the facts that fit the budget, in rank order, and what they cost.
// TotalTokens exceeds the budget only when the floor applied.
type FactSelection struct {
	IDs         []string
	TotalTokens int
	Truncated   bool
}

// SelectFactsWithinBudget spends maxTokens on the ranked facts front to back. An oversized fact skips
// only itself; ids without text are skipped without counting as truncation. When nothing fit,
// something was skipped and maxTokens > 0, the first fact with text is returned whole.
func SelectFactsWithinBudget(ids []string, textByID map[string]string, maxTokens int, count func(string) int) FactSelection {
	selected := []string{}
	total := 0
	skipped := false
	for _, id := range ids {
		text, ok := textByID[id]
		if !ok {
			continue
		}
		n := count(text)
		if total+n > maxTokens {
			skipped = true
			continue
		}
		total += n
		selected = append(selected, id)
	}
	if len(selected) == 0 && skipped && maxTokens > 0 {
		for _, id := range ids {
			if text, ok := textByID[id]; ok {
				selected = append(selected, id)
				total = count(text)
				break
			}
		}
	}
	return FactSelection{IDs: selected, TotalTokens: total, Truncated: skipped}
}

// ObservationSources is one observation's source fact ids, in observation-rank order.
type ObservationSources struct {
	ObservationID string
	SourceIDs     []string
}

// SourceFactSelection is the source facts that fit, in the order considered; Truncated reports a
// resolvable source left out of the map for budget.
type SourceFactSelection struct {
	IDs       []string
	Truncated bool
}

// SelectSourceFactsWithinBudget fills the source_facts map. A non-negative maxPerObservation gives
// every observation its own budget (each source counted once, charged to every budget it enters);
// otherwise maxTotal is shared, a negative maxTotal meaning unlimited.
func SelectSourceFactsWithinBudget(sourceIDs []string, byObservation []ObservationSources, textByID map[string]string,
	maxTotal, maxPerObservation int, count func(string) int) SourceFactSelection {
	selected := []string{}
	seen := map[string]bool{}
	skipped := map[string]bool{}
	take := func(id string) {
		if !seen[id] {
			seen[id] = true
			selected = append(selected, id)
		}
	}
	lost := func() bool {
		for id := range skipped {
			if !seen[id] {
				return true
			}
		}
		return false
	}

	if maxPerObservation >= 0 {
		tokens := map[string]int{}
		for _, obs := range byObservation {
			used := 0
			for _, id := range obs.SourceIDs {
				text, ok := textByID[id]
				if !ok {
					continue
				}
				n, ok := tokens[id]
				if !ok {
					n = count(text)
					tokens[id] = n
				}
				if used+n > maxPerObservation {
					skipped[id] = true
					continue
				}
				used += n
				take(id)
			}
		}
		return SourceFactSelection{IDs: selected, Truncated: lost()}
	}
	if maxTotal < 0 {
		for _, id := range sourceIDs {
			if _, ok := textByID[id]; ok {
				take(id)
			}
		}
		return SourceFactSelection{IDs: selected}
	}
	total := 0
	for _, id := range sourceIDs {
		text, ok := textByID[id]
		if !ok {
			continue
		}
		n := count(text)
		if total+n > maxTotal {
			skipped[id] = true
			continue
		}
		total += n
		take(id)
	}
	return SourceFactSelection{IDs: selected, Truncated: lost()}
}

// ChunkSlot is one rank position of the chunk order: a fact's own chunk, or an observation whose
// source chunks are expanded in its place.
type ChunkSlot struct {
	ID            string
	IsObservation bool
}

// CarriedSources is the source ids an observation already carried on its result; nil when it
// carried none.
type CarriedSources struct {
	ObservationID string
	SourceIDs     []string
}

// ChunkPlan is the chunk order of recall's top results before the observations' source chunks are
// known.
type ChunkPlan struct {
	Slots          []ChunkSlot
	ObservationIDs []string
	Carried        []CarriedSources
	seen           map[string]bool
}

// PlanChunks walks the top results in rank order: a result's chunk takes a slot the first time it
// is seen; an observation without a chunk takes a placeholder slot.
func PlanChunks(top []*recall.ScoredResult) *ChunkPlan {
	p := &ChunkPlan{Slots: []ChunkSlot{}, ObservationIDs: []string{}, seen: map[string]bool{}}
	carried := map[string]int{}
	for _, sr := range top {
		r := sr.Retrieval()
		hasChunk := r.ChunkID != nil && *r.ChunkID != ""
		switch {
		case hasChunk && !p.seen[*r.ChunkID]:
			p.Slots = append(p.Slots, ChunkSlot{ID: *r.ChunkID})
			p.seen[*r.ChunkID] = true
		case !hasChunk && r.FactType == "observation":
			p.Slots = append(p.Slots, ChunkSlot{ID: r.ID, IsObservation: true})
			p.ObservationIDs = append(p.ObservationIDs, r.ID)
			if i, ok := carried[r.ID]; ok {
				p.Carried[i].SourceIDs = r.SourceMemoryIDs
			} else {
				carried[r.ID] = len(p.Carried)
				p.Carried = append(p.Carried, CarriedSources{r.ID, r.SourceMemoryIDs})
			}
		}
	}
	return p
}

// ObservationChunks is the chunk ids of one observation's sources, as the store returns them.
type ObservationChunks struct {
	ObservationID string
	ChunkIDs      []string
}

// ChunkIDs flattens the plan into the ordered chunk ids, expanding each observation slot to its
// source chunks not already seen. byObservation is in the store's order; it decides which
// observation keeps a chunk two of them share.
func (p *ChunkPlan) ChunkIDs(byObservation []ObservationChunks) []string {
	expanded := map[string][]string{}
	for _, oc := range byObservation {
		for _, cid := range oc.ChunkIDs {
			if !p.seen[cid] {
				expanded[oc.ObservationID] = append(expanded[oc.ObservationID], cid)
				p.seen[cid] = true
			}
		}
	}
	ids := []string{}
	for _, s := range p.Slots {
		if s.IsObservation {
			ids = append(ids, expanded[s.ID]...)
		} else {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

// ChunkRow is a chunk as the store reads it.
type ChunkRow struct {
	Text  string
	Index int
}

// Chunk is one entry of the response's chunks map.
type Chunk struct {
	ID        string
	Text      string
	Index     int
	Truncated bool
}

// SelectChunksWithinBudget takes the chunks in order until one does not fit maxChunkTokens; that one
// is cut to the tokens left (when any are) and marked truncated, and the walk stops. Ids missing
// from rows are skipped. A repeated id keeps its first position and takes the later value.
func SelectChunksWithinBudget(ids []string, rows map[string]ChunkRow, maxChunkTokens int, count func(string) int,
	truncate func(string, int) string) (chunks []Chunk, totalTokens int) {
	chunks = []Chunk{}
	at := map[string]int{}
	put := func(c Chunk) {
		if i, ok := at[c.ID]; ok {
			chunks[i] = c
			return
		}
		at[c.ID] = len(chunks)
		chunks = append(chunks, c)
	}
	for _, id := range ids {
		row, ok := rows[id]
		if !ok {
			continue
		}
		n := count(row.Text)
		if totalTokens+n > maxChunkTokens {
			if remaining := maxChunkTokens - totalTokens; remaining > 0 {
				put(Chunk{ID: id, Text: truncate(row.Text, remaining), Index: row.Index, Truncated: true})
				totalTokens = maxChunkTokens
			}
			break
		}
		put(Chunk{ID: id, Text: row.Text, Index: row.Index})
		totalTokens += n
	}
	return chunks, totalTokens
}

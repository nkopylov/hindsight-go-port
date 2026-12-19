package reflect

import (
	"context"
	"fmt"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

func getOr(m *pyjson.OrderedMap, key string, def any) any {
	if m == nil {
		return def
	}
	if v, ok := m.Get(key); ok {
		return v
	}
	return def
}

func idSet(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func optStr(m *pyjson.OrderedMap, key string) (*string, error) {
	switch v := getOr(m, key, nil).(type) {
	case nil:
		return nil, nil
	case string:
		return &v, nil
	default:
		return nil, fmt.Errorf("1 validation error for MemoryFact\n%s\n  Input should be a valid string", key)
	}
}

func stringList(v any, key string) ([]string, error) {
	switch l := v.(type) {
	case nil:
		return nil, nil
	case []any:
		out := make([]string, len(l))
		for i, x := range l {
			s, ok := x.(string)
			if !ok {
				return nil, fmt.Errorf("1 validation error for MemoryFact\n%s.%d\n  Input should be a valid string", key, i)
			}
			out[i] = s
		}
		return out, nil
	}
	return nil, fmt.Errorf("1 validation error for MemoryFact\n%s\n  Input should be a valid list", key)
}

// stringMetadata is the dict[str, str] read contract: null values dropped, the rest as str().
func stringMetadata(v any) (*pyjson.OrderedMap, error) {
	if v == nil {
		return nil, nil
	}
	if s, ok := v.(string); ok {
		parsed, err := pyjson.LoadsString(s)
		if err != nil {
			return nil, err
		}
		v = parsed
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, fmt.Errorf("1 validation error for MemoryFact\nmetadata\n  Input should be a valid dictionary")
	}
	out := pyjson.NewOrderedMap()
	for k, x := range m.All() {
		if x != nil {
			out.Set(k, pyStr(x))
		}
	}
	return out, nil
}

// observationFact is an observation the search_observations tool returned, as a MemoryFact with
// empty text and the observation fact type unless the output names others.
func observationFact(obs *pyjson.OrderedMap) (Fact, error) {
	f := Fact{FactType: "observation"}
	id, ok := getOr(obs, "id", nil).(string)
	if !ok {
		return f, fmt.Errorf("1 validation error for MemoryFact\nid\n  Input should be a valid string")
	}
	f.ID = id
	for _, s := range []struct {
		key string
		dst *string
	}{{"text", &f.Text}, {"fact_type", &f.FactType}} {
		if v, ok := obs.Get(s.key); ok {
			str, isStr := v.(string)
			if !isStr {
				return f, fmt.Errorf("1 validation error for MemoryFact\n%s\n  Input should be a valid string", s.key)
			}
			*s.dst = str
		}
	}
	var err error
	for _, s := range []struct {
		key string
		dst **string
	}{{"context", &f.Context}, {"occurred_start", &f.OccurredStart}, {"occurred_end", &f.OccurredEnd},
		{"mentioned_at", &f.MentionedAt}, {"document_id", &f.DocumentID}, {"chunk_id", &f.ChunkID}} {
		if *s.dst, err = optStr(obs, s.key); err != nil {
			return f, err
		}
	}
	if f.Tags, err = stringList(getOr(obs, "tags", nil), "tags"); err != nil {
		return f, err
	}
	if f.Metadata, err = stringMetadata(getOr(obs, "metadata", nil)); err != nil {
		return f, err
	}
	return f, nil
}

// collectBasedOn walks the tool trace in order: the memories recall and expand returned and the
// observations searched, first sighting of an id only and, when the answer cited ids, only
// those; then the mental models searched or looked up, with the content a read returned when
// there was one; then every loaded directive.
func collectBasedOn(res *Result, dirs []Directive) (BasedOn, error) {
	var b BasedOn
	lists := map[string]*[]Fact{"world": &b.World, "experience": &b.Experience, "opinion": &b.Opinion, "observation": &b.Observation}
	usedMem, usedObs := idSet(res.UsedMemoryIDs), idSet(res.UsedObservationIDs)
	seen := map[string]bool{}
	answeredFrom := res.ToolTrace
	if res.Abstained {
		answeredFrom = nil
	}
	for _, tc := range answeredFrom {
		switch tc.Tool {
		case "recall", "expand":
			mems, err := tools.ReturnedMemories(tc.Tool, tc.Output)
			if err != nil {
				return b, err
			}
			for _, m := range mems {
				if seen[m.ID] || (len(usedMem) > 0 && !usedMem[m.ID]) {
					continue
				}
				seen[m.ID] = true
				if l, ok := lists[m.FactType]; ok {
					*l = append(*l, Fact{ID: m.ID, Text: m.Text, FactType: m.FactType, Context: m.Context,
						OccurredStart: m.OccurredStart, OccurredEnd: m.OccurredEnd})
				}
			}
		case "search_observations":
			raw, ok := tc.Output.Get("observations")
			if !ok {
				continue
			}
			items, err := pyval.Iter(raw)
			if err != nil {
				return b, err
			}
			for _, it := range items {
				obs, _ := it.(*pyjson.OrderedMap)
				id := getOr(obs, "id", nil)
				if !pyval.Truthy(id) {
					continue
				}
				key := pyStr(id)
				if seen[key] || (len(usedObs) > 0 && !usedObs[key]) {
					continue
				}
				seen[key] = true
				f, err := observationFact(obs)
				if err != nil {
					return b, err
				}
				b.Observation = append(b.Observation, f)
			}
		}
	}

	usedModels := idSet(res.UsedMentalModelIDs)
	readContents := map[string]any{}
	for _, tc := range res.ToolTrace {
		if tc.Tool != "read_mental_models" {
			continue
		}
		list, _ := getOr(tc.Output, "mental_models", []any{}).([]any)
		for _, it := range list {
			m, _ := it.(*pyjson.OrderedMap)
			if id := getOr(m, "id", nil); pyval.Truthy(id) {
				readContents[pyStr(id)] = getOr(m, "content", "")
			}
		}
	}
	seenModels := map[string]bool{}
	addModel := func(model *pyjson.OrderedMap, content any) {
		id := getOr(model, "id", nil)
		if !pyval.Truthy(id) {
			return
		}
		key := pyStr(id)
		if seenModels[key] || (len(usedModels) > 0 && !usedModels[key]) {
			return
		}
		seenModels[key] = true
		ctx := pyStr(getOr(model, "type", "concept")) + " (" + pyStr(getOr(model, "subtype", "structural")) + ")"
		b.MentalModels = append(b.MentalModels, Fact{ID: key, FactType: "mental-models", Context: &ctx,
			Text: pyStr(getOr(model, "name", "")) + ": " + pyStr(content)})
	}
	for _, tc := range answeredFrom {
		switch tc.Tool {
		case "get_mental_model":
			if !pyval.Truthy(getOr(tc.Output, "found", nil)) {
				continue
			}
			if model, ok := getOr(tc.Output, "model", nil).(*pyjson.OrderedMap); ok {
				addModel(model, getOr(model, "content", ""))
			}
		case "search_mental_models":
			list, _ := getOr(tc.Output, "mental_models", []any{}).([]any)
			for _, it := range list {
				model, _ := it.(*pyjson.OrderedMap)
				content := any(nil)
				if id := getOr(model, "id", nil); id != nil {
					content = readContents[pyStr(id)]
				}
				if !pyval.Truthy(content) {
					content = getOr(model, "content", nil)
				}
				if !pyval.Truthy(content) {
					content = getOr(model, "snippet", "")
				}
				addModel(model, content)
			}
		}
	}
	for _, d := range dirs {
		b.Directives = append(b.Directives, DirectiveInfo(d))
	}
	return b, nil
}

func isoOpt(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := pyfmt.Isoformat(t.UTC())
	return &s
}

// hydrate replaces each cited memory by what the store holds for it now (one read for all of
// them): its document, chunk, tags, metadata and mention time; a memory deleted since keeps what
// the tool saw.
func hydrate(b *BasedOn, stored []pgstore.StoredMemory) error {
	byID := make(map[string]*pgstore.StoredMemory, len(stored))
	for i := range stored {
		byID[stored[i].UnitID] = &stored[i]
	}
	for _, l := range []*[]Fact{&b.World, &b.Experience, &b.Opinion, &b.Observation} {
		for i := range *l {
			f := &(*l)[i]
			m := byID[f.ID]
			if m == nil {
				continue
			}
			f.DocumentID, f.ChunkID = m.DocumentID, m.ChunkID
			f.Tags = append([]string{}, m.Tags...)
			md, err := stringMetadata(m.Metadata)
			if err != nil {
				return err
			}
			f.Metadata = md
			if m.MentionedAt != nil {
				f.MentionedAt = isoOpt(m.MentionedAt)
			}
		}
	}
	return nil
}

func (s *Service) basedOn(ctx context.Context, bankID string, res *Result, dirs []Directive) (BasedOn, error) {
	b, err := collectBasedOn(res, dirs)
	if err != nil {
		return b, err
	}
	facts := b.Memories()
	if len(facts) == 0 {
		return b, nil
	}
	ids := make([]string, len(facts))
	for i, f := range facts {
		ids[i] = f.ID
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return b, err
	}
	stored, err := s.Store.GetMemories(ctx, c.Conn, bankID, ids)
	c.Release()
	if err != nil {
		return b, err
	}
	return b, hydrate(&b, stored)
}

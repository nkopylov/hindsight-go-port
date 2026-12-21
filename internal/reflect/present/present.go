// Package present writes reflect tool results into the prompt form the model reads: short aliases
// for ids, minute-precision timestamps in the bank's zone, repeated items listed under
// already_shown, and the reverse mapping of aliases the model writes back.
//
// Values are internal/pyjson values: nil, bool, string, int, int64, *big.Int, float64, []any and
// *pyjson.OrderedMap.
package present

import (
	"strconv"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// UnverifiedID replaces a UUID in the answer that the model was never shown.
const UnverifiedID = "[unverified id]"

var (
	listPrefix   = map[string]string{"memories": "f", "observations": "o", "mental_models": "p"}
	constantType = map[string]string{"observations": "observation"}
	dateFields   = map[string]bool{"mentioned_at": true, "occurred_start": true, "occurred_end": true, "updated_at": true, "created_at": true}
	// textOnlyFields is what a memory keeps for a caller that asks for its text only.
	textOnlyFields = map[string]bool{"id": true, "text": true, "name": true, "content": true, "snippet": true,
		"fact_type": true, "type": true, "source_fact_ids": true, "mentioned_at": true, "occurred_start": true,
		"occurred_end": true, "updated_at": true, "created_at": true}
)

type shownKey struct {
	list, id   string
	hasContent bool
}

// Presenter is the per-reflect state: the alias table and which items the model has already read.
type Presenter struct {
	tz        *time.Location
	aliasByID map[string]string
	idByAlias map[string]string
	counters  map[string]int
	shown     map[shownKey]struct{}
	seen      map[string]struct{}
	textOnly  bool
}

// New returns a presenter showing timestamps in tz (UTC when nil). With textOnly a memory is shown
// as its text and dates only, without its entities, tags and metadata.
func New(tz *time.Location, textOnly bool) *Presenter {
	if tz == nil {
		tz = time.UTC
	}
	return &Presenter{tz: tz, aliasByID: map[string]string{}, idByAlias: map[string]string{}, counters: map[string]int{},
		shown: map[shownKey]struct{}{}, seen: map[string]struct{}{}, textOnly: textOnly}
}

// See records the UUIDs in text the model reads, so the answer may repeat them.
func (p *Presenter) See(text string) {
	for _, s := range findUUIDs(text) {
		p.seen[asciiLower(text[s[0]:s[1]])] = struct{}{}
	}
}

// DropUnseenIDs replaces every UUID in text the model was never shown with UnverifiedID.
func (p *Presenter) DropUnseenIDs(text string) string {
	return replaceSpans(text, findUUIDs(text), func(m string) string {
		if _, ok := p.seen[asciiLower(m)]; ok {
			return m
		}
		return UnverifiedID
	})
}

// Alias returns the alias of rawID, handing out the next one under prefix on first sight.
func (p *Presenter) Alias(rawID, prefix string) string {
	if a, ok := p.aliasByID[rawID]; ok {
		return a
	}
	p.counters[prefix]++
	a := prefix + strconv.Itoa(p.counters[prefix])
	p.aliasByID[rawID] = a
	p.idByAlias[a] = rawID
	return a
}

// Aliases lists every alias handed out under prefix, in order.
func (p *Presenter) Aliases(prefix string) []string {
	out := make([]string, p.counters[prefix])
	for i := range out {
		out[i] = prefix + strconv.Itoa(i+1)
	}
	return out
}

// Resolve maps every alias in a tool call's arguments back to its real id: exact alias strings
// anywhere except under query and reason, and aliases cited in the prose of answer and markdown.
func (p *Presenter) Resolve(value any) any {
	switch x := value.(type) {
	case string:
		if aliasShaped(x) {
			if id, ok := p.idByAlias[x]; ok {
				return id
			}
		}
		return x
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = p.Resolve(v)
		}
		return out
	case *pyjson.OrderedMap:
		if x == nil {
			return value
		}
		out := pyjson.NewOrderedMap()
		for k, v := range x.All() {
			switch k {
			case "query", "reason":
				out.Set(k, v)
			case "answer", "markdown":
				out.Set(k, p.resolveProse(v))
			default:
				out.Set(k, p.Resolve(v))
			}
		}
		return out
	}
	return value
}

// ResolveText swaps every alias of this reflect cited in free text for its real id.
func (p *Presenter) ResolveText(text string) string {
	return replaceSpans(text, findAliasCitations(text), func(m string) string {
		if id, ok := p.idByAlias[m]; ok {
			return id
		}
		return m
	})
}

func (p *Presenter) resolveProse(value any) any {
	switch x := value.(type) {
	case string:
		return p.ResolveText(x)
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = p.resolveProse(v)
		}
		return out
	case *pyjson.OrderedMap:
		if x == nil {
			return value
		}
		out := pyjson.NewOrderedMap()
		for k, v := range x.All() {
			out.Set(k, p.resolveProse(v))
		}
		return out
	}
	return value
}

// Present returns the prompt form of one tool result; output itself is never changed. An error is
// a *pyval.Exception (a timestamp fromisoformat rejects, a source fact that is not an object).
func (p *Presenter) Present(output any) (any, error) {
	raw, err := pyjson.Dumps(output, pyjson.Options{EnsureASCII: true, DefaultStr: true})
	if err != nil {
		return nil, err
	}
	p.See(raw)
	m, ok := output.(*pyjson.OrderedMap)
	if !ok || m == nil {
		return output, nil
	}
	if _, isErr := m.Get("error"); isErr {
		return output, nil
	}
	shown := pyjson.NewOrderedMap()
	out := pyjson.NewOrderedMap()
	for key, value := range m.All() {
		prefix, isList := listPrefix[key]
		list, isSlice := value.([]any)
		obj, isObj := value.(*pyjson.OrderedMap)
		isObj = isObj && obj != nil
		switch {
		case isList && isSlice:
			items := []any{}
			for _, item := range list {
				im, ok := item.(*pyjson.OrderedMap)
				var idv any
				if ok && im != nil {
					idv, ok = im.Get("id")
				}
				if !ok || im == nil {
					items = append(items, item)
					continue
				}
				id := pyStr(idv)
				alias := p.Alias(id, prefix)
				_, hasContent := im.Get("content")
				k := shownKey{key, id, hasContent}
				if _, dup := p.shown[k]; dup {
					prev, _ := shown.Get(key)
					l, _ := prev.([]any)
					shown.Set(key, append(l, alias))
					continue
				}
				p.shown[k] = struct{}{}
				pi, err := p.presentItem(im, key, alias)
				if err != nil {
					return nil, err
				}
				items = append(items, pi)
			}
			if _, sawShown := shown.Get(key); len(items) > 0 || !sawShown {
				out.Set(key, items)
			}
		case key == "chunks" && isObj:
			chunks := pyjson.NewOrderedMap()
			for cid, chunk := range obj.All() {
				alias := p.Alias(cid, "c")
				pc, err := p.presentChunk(chunk)
				if err != nil {
					return nil, err
				}
				chunks.Set(alias, pc)
			}
			out.Set(key, chunks)
		case key == "source_facts" && isObj:
			facts := pyjson.NewOrderedMap()
			for fid, fact := range obj.All() {
				alias := p.Alias(fid, "f")
				fm, ok := fact.(*pyjson.OrderedMap)
				if !ok || fm == nil {
					return nil, &pyval.Exception{Class: "AttributeError", Msg: "'" + pyval.TypeName(fact) + "' object has no attribute 'items'"}
				}
				pi, err := p.presentItem(fm, "memories", alias)
				if err != nil {
					return nil, err
				}
				facts.Set(alias, pi)
			}
			out.Set(key, facts)
		case key == "results" && isSlice:
			results := make([]any, len(list))
			for i, r := range list {
				rm, ok := r.(*pyjson.OrderedMap)
				if !ok || rm == nil {
					results[i] = r
					continue
				}
				pr, err := p.presentExpansion(rm)
				if err != nil {
					return nil, err
				}
				results[i] = pr
			}
			out.Set(key, results)
		case key == "count":
		default:
			out.Set(key, value)
		}
	}
	if shown.Len() > 0 {
		out.Set("already_shown", shown)
	}
	return out, nil
}

func (p *Presenter) presentItem(item *pyjson.OrderedMap, listKey, alias string) (*pyjson.OrderedMap, error) {
	constant, hasConstant := constantType[listKey]
	out := pyjson.NewOrderedMap()
	for field, value := range item.All() {
		if p.textOnly && !textOnlyFields[field] {
			continue
		}
		switch {
		case field == "id":
			out.Set("id", alias)
		case (field == "fact_type" || field == "type") && hasConstant && isString(value, constant):
		case field == "source_fact_ids" && isList(value):
			l := value.([]any)
			ids := make([]any, len(l))
			for i, v := range l {
				ids[i] = p.Alias(pyStr(v), "f")
			}
			out.Set(field, ids)
		case dateFields[field]:
			v, err := CompactTimestamp(value, p.tz)
			if err != nil {
				return nil, err
			}
			out.Set(field, v)
		default:
			out.Set(field, value)
		}
	}
	if end, ok := out.Get("occurred_end"); ok {
		if start, _ := out.Get("occurred_start"); pyEqual(end, start) {
			out = without(out, "occurred_end")
		}
	}
	return out, nil
}

// presentExpansion is one expand result: the memory under its alias, its chunk as recall shows chunks.
func (p *Presenter) presentExpansion(result *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	out := pyjson.NewOrderedMap()
	for k, v := range result.All() {
		out.Set(k, v)
	}
	if id, ok := result.Get("memory_id"); ok {
		if alias, known := p.aliasByID[pyStr(id)]; known {
			out.Set("memory_id", alias)
		}
	}
	if memory, ok := get(result, "memory").(*pyjson.OrderedMap); ok && memory != nil {
		if id, hasID := memory.Get("id"); hasID {
			prefix := "f"
			if isString(get(memory, "type"), "observation") {
				prefix = "o"
			}
			alias := p.Alias(pyStr(id), prefix)
			out.Set("memory_id", alias)
			pm, err := p.presentItem(memory, "memories", alias)
			if err != nil {
				return nil, err
			}
			out.Set("memory", pm)
		}
	}
	if chunk, ok := get(result, "chunk").(*pyjson.OrderedMap); ok && chunk != nil {
		pc, err := p.presentChunk(chunk)
		if err != nil {
			return nil, err
		}
		out.Set("chunk", pc)
		if id, hasID := chunk.Get("id"); hasID {
			pc.(*pyjson.OrderedMap).Set("id", p.Alias(pyStr(id), "c"))
		}
	}
	return out, nil
}

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func (p *Presenter) presentChunk(chunk any) (any, error) {
	m, ok := chunk.(*pyjson.OrderedMap)
	if !ok || m == nil {
		return chunk, nil
	}
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		switch {
		case k == "chunk_index" || k == "truncated":
		case dateFields[k]:
			cv, err := CompactTimestamp(v, p.tz)
			if err != nil {
				return nil, err
			}
			out.Set(k, cv)
		default:
			out.Set(k, v)
		}
	}
	if t, ok := m.Get("truncated"); ok && pyval.Truthy(t) {
		out.Set("truncated", true)
	}
	return out, nil
}

func isString(v any, want string) bool {
	s, ok := v.(string)
	return ok && s == want
}

func isList(v any) bool {
	_, ok := v.([]any)
	return ok
}

func without(m *pyjson.OrderedMap, drop ...string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		skip := false
		for _, d := range drop {
			skip = skip || k == d
		}
		if !skip {
			out.Set(k, v)
		}
	}
	return out
}

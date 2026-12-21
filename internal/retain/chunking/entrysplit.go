package chunking

import (
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// maxEnvelopeShare bounds how much of each piece of a split entry the repeated fields may take;
// above it the entry is split as plain text.
const maxEnvelopeShare = 0.25

var stringCutSeparators = []string{"\n\n", "\n", ". ", "! ", "? ", "; ", ", ", " "}

func dumpsRaw(v any) string { return dumps(v, false) }

// splitString cuts text into pieces whose JSON form fits budget; the pieces join back to text.
// ok is false when not even one character fits.
func splitString(text string, budget int) ([]string, bool) {
	rs := []rune(text)
	var pieces []string
	for len(rs) > 0 {
		low, high := 0, min(len(rs), budget)
		for low < high {
			mid := (low + high + 1) / 2
			if runeLen(dumpsRaw(string(rs[:mid]))) <= budget {
				low = mid
			} else {
				high = mid - 1
			}
		}
		if low == 0 {
			return nil, false
		}
		if low < len(rs) {
			head := string(rs[:low])
			for _, sep := range stringCutSeparators {
				if at := strings.LastIndex(head, sep); at >= 0 {
					atRunes := runeLen(head[:at])
					if atRunes+runeLen(sep) > low/2 {
						low = atRunes + runeLen(sep)
						break
					}
				}
			}
		}
		pieces = append(pieces, string(rs[:low]))
		rs = rs[low:]
	}
	return pieces, true
}

// splitJSONValue splits a JSON value into pieces of the same shape, each serializing within
// budget: a dict splits its largest field and keeps the others, a list is cut between items, a
// string as text. ok is false when it cannot, or when the repeated part would leave less than
// floor characters for the content.
func splitJSONValue(value any, budget int, floor float64) ([]any, bool) {
	if runeLen(dumpsRaw(value)) <= budget {
		return []any{value}, true
	}
	if float64(budget) < floor {
		return nil, false
	}
	switch v := value.(type) {
	case string:
		ss, ok := splitString(v, budget)
		if !ok {
			return nil, false
		}
		out := make([]any, len(ss))
		for i, s := range ss {
			out[i] = s
		}
		return out, true
	case []any:
		var pieces []any
		var group []any
		groupSize := 2
		for _, it := range v {
			itemSize := runeLen(dumpsRaw(it))
			added := itemSize
			if len(group) > 0 {
				added += 2
			}
			if len(group) > 0 && groupSize+added > budget {
				pieces = append(pieces, group)
				group, groupSize = nil, 2
				added = itemSize
			}
			if groupSize+added <= budget {
				group = append(group, it)
				groupSize += added
				continue
			}
			parts, ok := splitJSONValue(it, budget-2, floor)
			if !ok {
				return nil, false
			}
			for _, p := range parts {
				pieces = append(pieces, []any{p})
			}
		}
		if len(group) > 0 {
			pieces = append(pieces, group)
		}
		return pieces, true
	case *pyjson.OrderedMap:
		if v.Len() == 0 {
			return nil, false
		}
		key, best := "", -1
		for k, x := range v.All() {
			if n := runeLen(dumpsRaw(x)); n > best {
				key, best = k, n
			}
		}
		inner, _ := v.Get(key)
		var empty any
		switch inner.(type) {
		case string:
			empty = ""
		case []any:
			empty = []any{}
		case *pyjson.OrderedMap:
			empty = pyjson.NewOrderedMap()
		default:
			return nil, false
		}
		envelope := runeLen(dumpsRaw(withField(v, key, empty))) - runeLen(dumpsRaw(empty))
		parts, ok := splitJSONValue(inner, budget-envelope, floor)
		if !ok {
			return nil, false
		}
		out := make([]any, len(parts))
		for i, p := range parts {
			out[i] = withField(v, key, p)
		}
		return out, true
	}
	return nil, false
}

func withField(m *pyjson.OrderedMap, key string, v any) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, x := range m.All() {
		out.Set(k, x)
	}
	out.Set(key, v)
	return out
}

// splitStructuredEntry splits one oversized conversation turn or JSONL line into valid entries
// that keep its other fields, each within limit; ok is false when it cannot.
func splitStructuredEntry(entry any, limit int) ([]any, bool) {
	return splitJSONValue(entry, limit, float64(limit)*(1-maxEnvelopeShare))
}

// oversizedObjectChunks splits one oversized JSON object into objects that keep its other
// fields, or as plain text when it cannot be split that way.
func oversizedObjectChunks(text string, limit int, yield func(string) bool) bool {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return recursiveSplits(text, limit, separators, yield)
	}
	pieces, ok := splitStructuredEntry(llm.SanitizeValue(v), limit)
	if !ok {
		return recursiveSplits(text, limit, separators, yield)
	}
	for _, p := range pieces {
		if !yield(dumpsRaw(p)) {
			return false
		}
	}
	return true
}

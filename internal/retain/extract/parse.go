package extract

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// ParseOptions is what the lenient parse of one reply reads besides the reply.
type ParseOptions struct {
	Mode          string
	Causal        bool
	EventDate     *pyiso.Zoned
	EntityLabels  any
	AllowFreeForm bool
	// ExpectedKeys are the schema's fact keys; DriftedKeys leaves them out.
	ExpectedKeys []string
}

// ParseResult is one reply's facts. Malformed reports dropped entries that a re-ask could fix;
// Unreadable counts the facts that had none of the text keys, and DriftedKeys are their sorted
// keys outside ExpectedKeys. Dropped says why each fact without text keys and each invalid one was dropped.
type ParseResult struct {
	Facts       []Fact
	Malformed   bool
	Unreadable  int
	DriftedKeys []string
	Dropped     []string
}

// ParseFacts is the lenient parse of a reply's facts list. An error is a Python exception the
// parse itself raises on a value of the wrong type (it ends the chunk's extraction).
func ParseFacts(rawFacts []any, o ParseOptions) (ParseResult, error) {
	labels, err := entitylabels.Parse(o.EntityLabels)
	if err != nil {
		return ParseResult{}, err
	}
	var lookup map[string]bool
	if labels != nil {
		lookup = labels.Lookup()
	}
	var res ParseResult
	drifted := map[string]bool{}
	for i, item := range rawFacts {
		m, ok := item.(*pyjson.OrderedMap)
		if !ok {
			res.Malformed = true
			continue
		}
		f, invalid, err := parseFact(i, m, o, labels, lookup)
		if err != nil {
			return ParseResult{}, err
		}
		switch {
		case invalid != nil:
			res.Malformed = true
			res.Dropped = append(res.Dropped, fmt.Sprintf("failed to create Fact model for fact %d: %s", i, invalid.Error()))
		case f == nil:
			if o.Mode != "verbatim" && !hasAny(m, "what", "factual_core", "text") {
				res.Malformed = true
				res.Unreadable++
				for _, k := range m.Keys() {
					if !slices.Contains(o.ExpectedKeys, k) {
						drifted[k] = true
					}
				}
				res.Dropped = append(res.Dropped, fmt.Sprintf("fact %d has no 'what'/'factual_core'/'text' field; keys present: %s",
					i, strings.Join(slices.Sorted(slices.Values(m.Keys())), ", ")))
			}
		default:
			res.Facts = append(res.Facts, *f)
		}
	}
	for k := range drifted {
		res.DriftedKeys = append(res.DriftedKeys, k)
	}
	slices.Sort(res.DriftedKeys)
	return res, nil
}

func hasAny(m *pyjson.OrderedMap, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m.Get(k); ok {
			return true
		}
	}
	return false
}

// getValue is the parse's get_value: the field when truthy and its str() is not N/A, else nil.
func getValue(m *pyjson.OrderedMap, field string) any {
	v, _ := m.Get(field)
	if pyval.Truthy(v) && pyfmt.Upper(pyStr(v)) != "N/A" {
		return v
	}
	return nil
}

// parseFact builds the fact at index i: nil when the entry had no text, or with invalid what the Fact
// model rejected.
func parseFact(i int, m *pyjson.OrderedMap, o ParseOptions, labels *entitylabels.Config, lookup map[string]bool) (f *Fact, invalid *pyerrors.ValidationError, err error) {
	what := getValue(m, "what")
	when := getValue(m, "when")
	where := getValue(m, "where")
	who := getValue(m, "who")
	why := getValue(m, "why")
	if what == nil {
		what = getValue(m, "factual_core")
	}
	if what == nil {
		what = getValue(m, "text")
	}
	if what == nil && o.Mode != "verbatim" {
		return nil, nil, nil
	}

	f = &Fact{FactType: "world"}
	rawType, _ := m.Get("fact_type")
	switch rawType {
	case "assistant":
		f.FactType = "experience"
	case "world":
	default:
		if k, _ := m.Get("fact_kind"); k == "assistant" {
			f.FactType = "experience"
		}
	}
	kind := "conversation"
	if k, ok := m.Get("fact_kind"); ok {
		if s, _ := k.(string); s == "event" || s == "other" {
			kind = s
		}
	}

	var wrong []pyerrors.LineError
	reject := func(field, kind, msg string, v any) {
		wrong = append(wrong, pyerrors.LineError{Loc: []any{field}, Type: kind, Msg: msg, Input: pyval.ToFmt(v)})
	}
	if o.Mode != "verbatim" {
		parts := []any{what}
		if when != nil {
			parts = append(parts, "When: "+pyStr(when))
		}
		if where != nil {
			parts = append(parts, "Where: "+pyStr(where))
		}
		if who != nil {
			parts = append(parts, "Involving: "+pyStr(who))
		}
		if why != nil {
			parts = append(parts, why)
		}
		text, err := joinStrings(" | ", parts)
		if err != nil {
			return nil, nil, err
		}
		f.Fact = text
	}

	if kind == "event" {
		start := getValue(m, "occurred_start")
		if start == nil {
			inferred, err := InferTemporalDate(f.Fact, o.EventDate)
			if err != nil {
				return nil, nil, err
			}
			if inferred != nil {
				start = *inferred
			}
		}
		end := getValue(m, "occurred_end")
		if end == nil && pyval.Truthy(start) {
			end = start
		}
		var ok bool
		if f.OccurredStart, ok = optStr(start); !ok {
			reject("occurred_start", "string_type", "Input should be a valid string", start)
		}
		if f.OccurredEnd, ok = optStr(end); !ok {
			reject("occurred_end", "string_type", "Input should be a valid string", end)
		}
	}

	ents := CoerceEntityStrings(getValue(m, "entities"))
	if labels != nil && len(labels.Attributes) > 0 {
		var err error
		if ents, err = applyLabels(m, ents, labels, lookup); err != nil {
			return nil, nil, err
		}
		if !o.AllowFreeForm {
			items, err := pyval.Iter(ents)
			if err != nil {
				return nil, nil, err
			}
			kept := []any{}
			for _, e := range items {
				if labels.IsLabelEntity(e.(string), lookup) {
					kept = append(kept, e)
				}
			}
			ents = kept
		}
	} else if !o.AllowFreeForm {
		ents = []any{}
	}
	if pyval.Truthy(ents) {
		list, ok := ents.([]any)
		if !ok {
			reject("entities", "list_type", "Input should be a valid list", ents)
		}
		f.Entities = []string{}
		for _, e := range list {
			if s := llm.SanitizeText(e.(string)); pyfmt.Strip(s) != "" {
				f.Entities = append(f.Entities, s)
			}
		}
	}

	if o.Causal {
		rels, err := causalRelations(i, getValue(m, "causal_relations"))
		if err != nil {
			return nil, nil, err
		}
		f.CausalRelations = rels
	}

	if attributed := getValue(m, "from_attachments"); attributed != nil {
		items, err := pyval.Iter(attributed)
		if err != nil {
			return nil, nil, err
		}
		f.FromAttachments = []any{}
		for _, n := range items {
			switch x := n.(type) {
			case bool:
				f.FromAttachments = append(f.FromAttachments, int64(boolInt(x)))
			case int64, *big.Int:
				f.FromAttachments = append(f.FromAttachments, x)
			}
		}
	}

	if len(wrong) > 0 {
		return nil, &pyerrors.ValidationError{Title: "Fact", Errors: wrong}, nil
	}
	f.Fact = llm.SanitizeText(f.Fact)
	return f, nil, nil
}

func optStr(v any) (*string, bool) {
	if v == nil {
		return nil, true
	}
	s, ok := v.(string)
	if !ok {
		return nil, false
	}
	return &s, true
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// joinStrings is sep.join(parts), with str.join's TypeError for a non-string item.
func joinStrings(sep string, parts []any) (string, error) {
	out := ""
	for i, p := range parts {
		s, ok := p.(string)
		if !ok {
			return "", &pyval.Exception{Class: "TypeError",
				Msg: "sequence item " + itoa(i) + ": expected str instance, " + pyval.TypeName(p) + " found"}
		}
		if i > 0 {
			out += sep
		}
		out += s
	}
	return out, nil
}

func itoa(i int) string { return big.NewInt(int64(i)).String() }

func causalRelations(i int, raw any) ([]CausalRelation, error) {
	if raw == nil {
		return nil, nil
	}
	items, err := pyval.Iter(raw)
	if err != nil {
		return nil, err
	}
	var out []CausalRelation
	for _, it := range items {
		rel, ok := it.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		target, _ := rel.Get("target_index")
		rt, _ := rel.Get("relation_type")
		if target == nil || rt == nil {
			continue
		}
		lt, err := compareInt(target, 0, "<")
		if err != nil {
			return nil, err
		}
		if lt {
			continue
		}
		ge, err := compareInt(target, i, ">=")
		if err != nil {
			return nil, err
		}
		if ge {
			continue
		}
		idx, ok := laxInt(target)
		if !ok || rt != "caused_by" {
			continue
		}
		out = append(out, CausalRelation{RelationType: "caused_by", TargetFactIndex: idx})
	}
	return out, nil
}

// compareInt is v < n or v >= n for a JSON value, with Python's TypeError for a non-number.
func compareInt(v any, n int, op string) (bool, error) {
	var c int
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) {
			return false, nil
		}
		switch {
		case x < float64(n):
			c = -1
		case x > float64(n):
			c = 1
		}
	default:
		b, ok := pyval.BigInt(v)
		if !ok {
			return false, &pyval.Exception{Class: "TypeError",
				Msg: "'" + op + "' not supported between instances of '" + pyval.TypeName(v) + "' and 'int'"}
		}
		c = b.Cmp(big.NewInt(int64(n)))
	}
	if op == "<" {
		return c < 0, nil
	}
	return c >= 0, nil
}

// laxInt is pydantic's lax int of a number already known to lie in [0, i).
func laxInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		if x != math.Trunc(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return int(x), true
	default:
		b, ok := pyval.BigInt(v)
		if !ok || !b.IsInt64() {
			return 0, false
		}
		return int(b.Int64()), true
	}
}

func isNoneLabel(v string) bool {
	switch pyfmt.Lower(v) {
	case "none", "null", "n/a":
		return true
	}
	return false
}

// appendEntity is validated_entities.append(s), with the AttributeError of a non-list value.
func appendEntity(ents *any, s string) error {
	list, ok := (*ents).([]any)
	if !ok {
		return &pyval.Exception{Class: "AttributeError", Msg: "'" + pyval.TypeName(*ents) + "' object has no attribute 'append'"}
	}
	*ents = append(list, s)
	return nil
}

func applyLabels(m *pyjson.OrderedMap, ents any, labels *entitylabels.Config, lookup map[string]bool) (any, error) {
	data, _ := m.Get("labels")
	if !pyval.Truthy(data) {
		data = pyjson.NewOrderedMap()
	}
	dm, ok := data.(*pyjson.OrderedMap)
	if !ok {
		return ents, nil
	}
	items, err := pyval.Iter(ents)
	if err != nil {
		return nil, err
	}
	existing := map[string]bool{}
	for _, e := range items {
		existing[pyfmt.Lower(e.(string))] = true
	}
	for _, g := range labels.Attributes {
		value, _ := dm.Get(g.Key)
		if !pyval.Truthy(value) {
			continue
		}
		values, isList := value.([]any)
		if !isList {
			values = []any{value}
		}
		if g.Type == "map" && len(g.Fields) > 0 {
			for _, obj := range values {
				if om, ok := obj.(*pyjson.OrderedMap); ok {
					if err := mapEntities(om, g.Fields, g.Key+":", &ents, existing); err != nil {
						return nil, err
					}
				}
			}
			continue
		}
		for _, v := range values {
			s, ok := v.(string)
			if !ok || pyfmt.Strip(s) == "" || isNoneLabel(s) {
				continue
			}
			label := g.Key + ":" + pyfmt.Strip(s)
			low := pyfmt.Lower(label)
			if existing[low] {
				continue
			}
			if g.Type == "text" || g.Type == "multi-text" || lookup[low] {
				if err := appendEntity(&ents, label); err != nil {
					return nil, err
				}
				existing[low] = true
			}
		}
	}
	return ents, nil
}

func mapEntities(obj *pyjson.OrderedMap, fields []entitylabels.Field, prefix string, ents *any, existing map[string]bool) error {
	add := func(label string) error {
		low := pyfmt.Lower(label)
		if existing[low] {
			return nil
		}
		if err := appendEntity(ents, label); err != nil {
			return err
		}
		existing[low] = true
		return nil
	}
	for _, fld := range fields {
		v, _ := obj.Get(fld.Name)
		if s, ok := v.(string); v == nil || (ok && s == "") {
			continue
		}
		switch {
		case fld.Type == "map" && len(fld.Fields) > 0:
			subs, isList := v.([]any)
			if !isList {
				subs = []any{v}
			}
			for _, sub := range subs {
				if om, ok := sub.(*pyjson.OrderedMap); ok {
					if err := mapEntities(om, fld.Fields, prefix+fld.Name+":", ents, existing); err != nil {
						return err
					}
				}
			}
		case fld.Type == "multi-values" || fld.Type == "multi-text":
			vals, isList := v.([]any)
			if !isList {
				vals = []any{v}
			}
			for _, x := range vals {
				s, ok := x.(string)
				if !ok || pyfmt.Strip(s) == "" || isNoneLabel(s) {
					continue
				}
				if err := add(prefix + fld.Name + ":" + pyfmt.Strip(s)); err != nil {
					return err
				}
			}
		default:
			s, ok := v.(string)
			if !ok || pyfmt.Strip(s) == "" || isNoneLabel(s) {
				continue
			}
			if err := add(prefix + fld.Name + ":" + pyfmt.Strip(s)); err != nil {
				return err
			}
		}
	}
	return nil
}

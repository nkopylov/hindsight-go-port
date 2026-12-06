// Package entitylabels reads the bank's entity_labels config for the label groups whose values
// are projected into a fact's tags, and decides which of a fact's tags came from that projection.
package entitylabels

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// TagKeys are the lowercased keys of the label groups flagged tag: true. raw is the resolved
// entity_labels value: nil, a list of groups, or {"attributes": [...]}; the stored config was
// validated when it was written.
func TagKeys(raw any) (map[string]bool, error) {
	var items []any
	switch x := raw.(type) {
	case nil:
		return map[string]bool{}, nil
	case []any:
		items = x
	case *pyjson.OrderedMap:
		attrs, _ := x.Get("attributes")
		if !pyval.Truthy(attrs) {
			return map[string]bool{}, nil
		}
		var err error
		if items, err = pyval.Iter(attrs); err != nil {
			return nil, err
		}
	default:
		return map[string]bool{}, nil
	}
	out := map[string]bool{}
	for _, it := range items {
		g, ok := it.(*pyjson.OrderedMap)
		if !ok {
			return nil, fmt.Errorf("entity label group %s is not an object", pyval.Repr(it))
		}
		k, _ := g.Get("key")
		key, ok := k.(string)
		if !ok {
			return nil, fmt.Errorf("entity label group key %s is not a string", pyval.Repr(k))
		}
		t, _ := g.Get("tag")
		tag, err := laxBool(t)
		if err != nil {
			return nil, err
		}
		if tag && key != "" {
			out[pyfmt.Lower(key)] = true
		}
	}
	return out, nil
}

func laxBool(v any) (bool, error) {
	switch x := v.(type) {
	case nil:
		return false, nil
	case bool:
		return x, nil
	case int64:
		if x == 0 || x == 1 {
			return x == 1, nil
		}
	case float64:
		if x == 0 || x == 1 {
			return x == 1, nil
		}
	case string:
		switch strings.ToLower(x) {
		case "0", "off", "f", "false", "n", "no":
			return false, nil
		case "1", "on", "t", "true", "y", "yes":
			return true, nil
		}
	}
	return false, fmt.Errorf("entity label group tag %s is not a boolean", pyval.Repr(v))
}

// SplitLabelTags is the subset of tags whose key (before the first ':') is a label tag key.
func SplitLabelTags(tags []string, keys map[string]bool) []string {
	if len(tags) == 0 || len(keys) == 0 {
		return nil
	}
	var out []string
	for _, t := range tags {
		if k, _, ok := strings.Cut(t, ":"); ok && keys[pyfmt.Lower(k)] {
			out = append(out, t)
		}
	}
	return out
}

// CarriedLabelTags are the label tags a unit keeps when its document's tags are rewritten: tags
// the config claims, plus any key:value tag the document itself does not carry. documentTags is
// the document's tags before the rewrite; nil (unknown) falls back to the config keys alone.
func CarriedLabelTags(existing []string, keys map[string]bool, documentTags []string) []string {
	if len(existing) == 0 {
		return nil
	}
	byConfig := SplitLabelTags(existing, keys)
	var out []string
	for _, t := range existing {
		if slices.Contains(byConfig, t) ||
			(documentTags != nil && strings.Contains(t, ":") && !slices.Contains(documentTags, t)) {
			out = append(out, t)
		}
	}
	return out
}

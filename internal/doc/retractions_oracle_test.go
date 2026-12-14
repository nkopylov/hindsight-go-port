//go:build oracle

package doc

import (
	"math/rand/v2"
	"sort"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	rUUIDs = []string{
		"3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "DEADBEEF-0000-4000-8000-0000000000AA",
		"11111111-2222-4333-8444-555555555555", "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
	}
	rOddIDs = []string{"a", "a-b", "ab", "f1", "Straße", "STRASSE", "ſ", "s", "ı", "I", "İd", "\u212a", "k", "Привет", "привет",
		"x(y", "a)b", "q]", "[z", "u v", "t\nu", "日本", "naïve", "ΣΣ", "σς", "1", "", "\x00", "x,y", "`b`", "é"}
	rWords = []string{"alpha", "the", "Привет", "мир", "Grüße", "Straße", "naïve", "café", "日本語", "İstanbul", "Σσς", "\u212aelvin",
		"`code`", "**bold**", "a|b", "\t", " ", "\u00a0", "\u3000", "\u200b", "'q'", "foo()", "[]", "()", "[x]", "(y)", "2024.",
		"٣.", "３)", "o1-preview", "src/c2/x", "\x00", "\x07", "\r", "\r\n", "\n", "\n\n", "-", "_", ",", ";", ", ", "; ", "x"}
	rFactTypes = []string{"world", "experience", "observation", "opinion", "mental-models", "directives", "World"}
)

func rDropIDs(r *rand.Rand) []string {
	n := 1 + r.IntN(3)
	out := []string{}
	for range n {
		if r.IntN(5) == 0 {
			out = append(out, pick(r, rOddIDs))
		} else {
			out = append(out, pick(r, rUUIDs))
		}
	}
	return out
}

func rVariant(r *rand.Rand, id string) string {
	switch r.IntN(6) {
	case 0:
		return strings.ToUpper(id)
	case 1:
		return strings.ToLower(id)
	}
	return id
}

func rDropText(r *rand.Rand, ids []string) string {
	var b strings.Builder
	pool := append(append([]string{}, ids...), rUUIDs...)
	for range r.IntN(12) {
		i := rVariant(r, pick(r, pool))
		o := pick(r, rUUIDs)
		forms := []string{"[" + i + "]", "(" + i + ")", "[" + i + ", " + o + "]", "[" + o + "; " + i + "]", "[" + o + "," + i + " ,]",
			"[A](/m/" + i + ")", "[" + i + "](/m/" + i + ")", "[t](x " + i + " y)", "`" + i + "`", "(`" + i + "`)", i, "- " + i, "* " + i,
			"+ " + i, "1. " + i, "2) " + i, "١. " + i, "\n> " + i + "\n", "[[" + i + "]]", "([" + i + "])", " [" + i + "][" + o + "]",
			"[" + i + "] ", i + "1", "x" + i, "-" + i, i + "-", "_" + i, i + "é", "[ , " + i + " ; ]", "(" + i + ",", i + ";", "\x00"}
		if r.IntN(4) == 0 {
			b.WriteString(pick(r, rWords))
		} else {
			b.WriteString(pick(r, forms))
		}
		b.WriteString(pick(r, []string{" ", "", ". ", "\n", "\r\n", "\n\n", "x", "-", ", ", " \t", "\n   ", "\n1. ", "\n- ", pick(r, rWords)}))
	}
	return b.String()
}

func rFactID(r *rand.Rand) any {
	switch r.IntN(12) {
	case 0:
		return ""
	case 1:
		return nil
	case 2:
		return int64(r.IntN(3))
	case 3:
		return r.IntN(2) == 0
	case 4:
		return pick(r, []float64{0, 1.5, 2})
	case 5:
		return []any{"x"}
	case 6:
		return pick(r, rOddIDs)
	}
	return pick(r, rUUIDs)
}

func rBasedOn(r *rand.Rand) *pyjson.OrderedMap {
	if r.IntN(20) == 0 {
		return nil
	}
	m := pyjson.NewOrderedMap()
	for range r.IntN(5) {
		ft := pick(r, rFactTypes)
		if r.IntN(20) == 0 {
			m.Set(ft, pick(r, []any{"notalist", nil, int64(3), pyjson.NewOrderedMap()}))
			continue
		}
		facts := []any{}
		for range r.IntN(4) {
			switch r.IntN(8) {
			case 0:
				facts = append(facts, "bad")
			case 1:
				facts = append(facts, obj("text", "no id"))
			case 2:
				facts = append(facts, int64(7))
			default:
				facts = append(facts, obj("id", rFactID(r), "text", phrase(r, 0, 3), "type", ft))
			}
		}
		m.Set(ft, facts)
	}
	return m
}

func rLive(r *rand.Rand) []string {
	out := []string{}
	pool := append(append([]string{}, rUUIDs...), "0", "1", "2", "True", "False", "1.5", "2.0", "['x']", "a")
	for range r.IntN(6) {
		out = append(out, pick(r, pool))
	}
	return out
}

func sortedKeys(m map[string]bool) []any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return toAny(keys)
}

func TestOracleRetractions(t *testing.T) {
	targets := []struct {
		name, fn string
		gen      func(r *rand.Rand) ocase
	}{
		{"RetractBasedOnIDs", "doc.based_on_fact_ids", func(r *rand.Rand) ocase {
			b := rBasedOn(r)
			return ocase{map[string]any{"based_on": rawBasedOn(b)}, func() (any, error) { return toAny(BasedOnFactIDs(b)), nil }}
		}},
		{"RetractPartition", "doc.partition_retracted", func(r *rand.Rand) ocase {
			b, live := rBasedOn(r), rLive(r)
			return ocase{map[string]any{"based_on": rawBasedOn(b), "live_ids": live}, func() (any, error) {
				g := PartitionRetracted(b, set(live))
				return obj("facts", g.Facts, "cited_count", int64(g.CitedCount), "ids", sortedKeys(g.IDs()),
					"unresolvable", g.Unresolvable(), "truthy", g.Any()), nil
			}}
		}},
		{"RetractPrune", "doc.prune_based_on", func(r *rand.Rand) ocase {
			b, drop := rBasedOn(r), rLive(r)
			return ocase{map[string]any{"based_on": rawBasedOn(b), "drop_ids": drop}, func() (any, error) { return PruneBasedOn(b, set(drop)), nil }}
		}},
		{"RetractDropInline", "doc.drop_inline_citations", func(r *rand.Rand) ocase {
			drop := rDropIDs(r)
			d := NewDocument([]Section{})
			for si := range r.IntN(4) {
				s := Section{ID: pick(r, sids) + string(rune('a'+si)), Heading: phrase(r, 0, 2), Level: 1 + r.IntN(6), Blocks: []Block{}}
				for bi := range r.IntN(4) {
					text := rDropText(r, drop)
					if r.IntN(6) == 0 {
						text = pick(r, []string{rVariant(r, drop[0]), "- " + drop[0], "[" + drop[0] + "]\n", " \t", ""})
					}
					s.Blocks = append(s.Blocks, Block{ID: pick(r, bids) + string(rune('a'+bi)), Text: text})
				}
				d.Sections = append(d.Sections, s)
			}
			if r.IntN(15) == 0 {
				drop = []string{}
			}
			return ocase{map[string]any{"document": raw(d.ModelDump()), "drop_ids": drop}, func() (any, error) {
				return DropInlineCitations(d, set(drop)).ModelDump(), nil
			}}
		}},
		{"DropIds", "doc.drop_ids_from_text", func(r *rand.Rand) ocase {
			drop := rDropIDs(r)
			text := rDropText(r, drop)
			return ocase{map[string]any{"text": text, "drop_ids": drop}, func() (any, error) { return dropIDsFromText(text, set(drop)), nil }}
		}},
	}
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) { runOracle(t, tg.fn, tg.gen) })
	}
}

func rawBasedOn(b *pyjson.OrderedMap) any {
	if b == nil {
		return nil
	}
	return raw(b)
}

// Package entities resolves the entity names of retained facts: name intake, the word and number
// compatibility rules, the in-batch clustering of new names and the scoring of a mention against
// the candidates of the trigram probe.
package entities

import (
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// MaxNameChars is the longest entity name, in code points, intake keeps.
const MaxNameChars = 512

// DefaultType is the type an entity without one carries.
const DefaultType = "CONCEPT"

// Entity is one candidate name of a fact.
type Entity struct {
	Text    string
	Type    string
	Resolve bool
}

// Mention is an entity of the flat list handed to resolution: the fact's other entities are its
// Nearby list, and EventDate is the fact's date.
type Mention struct {
	Entity
	Nearby    []Entity
	EventDate *pyiso.Zoned
}

// UnitRef maps a flat mention back to its unit and its position in the unit's list.
type UnitRef struct {
	UnitID   string
	LocalIdx int
	FactDate *pyiso.Zoned
}

// NormalizeName collapses each run of whitespace to one space and strips the ends.
func NormalizeName(name string) string {
	var b strings.Builder
	inSpace := false
	for _, r := range name {
		if pyre.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
			}
			inSpace = true
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return pyfmt.Strip(b.String())
}

func keepName(name string) bool {
	return name != "" && utf8.RuneCountInString(name) <= MaxNameChars
}

// StoreEntityNames is the intake for a store that resolves names itself: normalized, blank and
// oversized names dropped, case-insensitive duplicates collapsed to the first spelling.
func StoreEntityNames(texts []string) []string {
	var names []string
	seen := map[string]bool{}
	for _, t := range texts {
		name := NormalizeName(t)
		lower := pyfmt.Lower(name)
		if !keepName(name) || seen[lower] {
			continue
		}
		seen[lower] = true
		names = append(names, name)
	}
	return names
}

// PrepareForResolution normalizes each fact's entities (dropping blank and oversized names and
// folding case-insensitive duplicates, whose Resolve flags are AND-ed) and flattens them in fact
// order. Facts beyond the shortest of the three inputs are ignored.
func PrepareForResolution(unitIDs []string, factDates []*pyiso.Zoned, perFact [][]Entity) ([]Mention, [][]Entity, []UnitRef) {
	perUnit := make([][]Entity, len(perFact))
	for i, list := range perFact {
		formatted := []Entity{}
		seen := map[string]int{}
		for _, e := range list {
			name := NormalizeName(e.Text)
			if !keepName(name) {
				continue
			}
			lower := pyfmt.Lower(name)
			if k, ok := seen[lower]; ok {
				formatted[k].Resolve = formatted[k].Resolve && e.Resolve
				continue
			}
			seen[lower] = len(formatted)
			formatted = append(formatted, Entity{Text: name, Type: e.Type, Resolve: e.Resolve})
		}
		perUnit[i] = formatted
	}
	var flat []Mention
	var refs []UnitRef
	n := min(len(unitIDs), len(perUnit), len(factDates))
	for i := range n {
		for local, e := range perUnit[i] {
			flat = append(flat, Mention{Entity: e, Nearby: perUnit[i], EventDate: factDates[i]})
			refs = append(refs, UnitRef{UnitID: unitIDs[i], LocalIdx: local, FactDate: factDates[i]})
		}
	}
	return flat, perUnit, refs
}

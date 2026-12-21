package jsonschema

import (
	"embed"
	"fmt"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

//go:generate mkdir -p static/consolidation/dedup
//go:generate cp ../../../testdata/schemas/consolidation/dedup/strict.json ../../../testdata/schemas/consolidation/dedup/provider.json static/consolidation/dedup/
//go:generate mkdir -p static/consolidation/facts-0
//go:generate cp ../../../testdata/schemas/consolidation/facts-0/strict.json ../../../testdata/schemas/consolidation/facts-0/provider.json static/consolidation/facts-0/
//go:generate mkdir -p static/consolidation/facts-strict-0
//go:generate cp ../../../testdata/schemas/consolidation/facts-strict-0/strict.json ../../../testdata/schemas/consolidation/facts-strict-0/provider.json static/consolidation/facts-strict-0/
//go:generate mkdir -p static/delta/operations
//go:generate cp ../../../testdata/schemas/delta/operations/strict.json ../../../testdata/schemas/delta/operations/provider.json static/delta/operations/
//go:generate mkdir -p static/scan/split
//go:generate cp ../../../testdata/schemas/scan/split/strict.json ../../../testdata/schemas/scan/split/provider.json static/scan/split/
//go:generate mkdir -p static/scan/related
//go:generate cp ../../../testdata/schemas/scan/related/strict.json ../../../testdata/schemas/scan/related/provider.json static/scan/related/

//go:embed static
var staticFS embed.FS

func load(variant, file string) *pyjson.OrderedMap {
	b, err := staticFS.ReadFile("static/" + variant + "/" + file)
	if err != nil {
		panic(err)
	}
	v, err := pyjson.Loads(b)
	if err != nil {
		panic(fmt.Sprintf("jsonschema: %s/%s: %v", variant, file, err))
	}
	return v.(*pyjson.OrderedMap)
}

func golden(name, variant string) *Schema {
	return &Schema{name: name, strict: load(variant, "strict.json"), provider: load(variant, "provider.json")}
}

// ConsolidationDedup is the dedup verdict model.
func ConsolidationDedup() *Schema {
	s := golden("_DedupDecision", "consolidation/dedup")
	s.native = s.provider
	return s
}

// DeltaOperations is the delta and retraction passes' operation list model.
func DeltaOperations() *Schema { return golden("DeltaOperationList", "delta/operations") }

// ScanSplit is the scan chunking split call's model.
func ScanSplit() *Schema { return golden("Split", "scan/split") }

// ScanRelate is the scan append relate call's model.
func ScanRelate() *Schema { return golden("Related", "scan/related") }

// ConsolidationFacts is the per-batch consolidation model with the batch's fact ids pinned as
// the enum of fact_id, in the given order.
func ConsolidationFacts(factIDs []string) *Schema {
	return consolidationFacts("consolidation/facts-0", factIDs)
}

// ConsolidationFactsStrict is ConsolidationFacts under strict schema: one entry shape per verdict.
func ConsolidationFactsStrict(factIDs []string) *Schema {
	return consolidationFacts("consolidation/facts-strict-0", factIDs)
}

func consolidationFacts(variant string, factIDs []string) *Schema {
	s := golden("_Constrained", variant)
	for _, m := range []*pyjson.OrderedMap{s.strict, s.provider} {
		defs, _ := m.Get("$defs")
		fact, _ := defs.(*pyjson.OrderedMap).Get("_Fact")
		props, _ := fact.(*pyjson.OrderedMap).Get("properties")
		id, _ := props.(*pyjson.OrderedMap).Get("fact_id")
		id.(*pyjson.OrderedMap).Set("enum", toAny(factIDs))
	}
	s.native = s.provider
	return s
}

package embed

import (
	"reflect"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

func TestIsDegenerateText(t *testing.T) {
	cases := map[string]bool{
		"": true, " ": true, "...": true, "…": true, "-": true, "--": true, "---": true, ".": true, "..": true, "•": true,
		"·": true, "*": true, "**": true, "***": true, "_,_": true, "_, _, _": true, "a": false, "ab": false, "a.": false,
		"__": true, "_": true, "é": false, "1": false, "!?": true, "  ...  ": true, "—": true, "–": true, "''": true,
		"``": true, "´": true, "\t\n": true, "ok": false, "Hi there": false, "x y": false, "_x": false, "١": false,
		"日": false, "..a": false, "?!.": true, "\"\"": true, ",,": true, "abc": false,
	}
	for text, want := range cases {
		if got := IsDegenerateText(text); got != want {
			t.Errorf("IsDegenerateText(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestProcessExtractedFacts(t *testing.T) {
	rel := func(i int) extract.CausalRelation {
		return extract.CausalRelation{RelationType: "caused_by", TargetFactIndex: i}
	}
	facts := []extract.ExtractedFact{
		{FactText: "Alice met Bob", CausalRelations: []extract.CausalRelation{}},
		{FactText: "...", CausalRelations: []extract.CausalRelation{rel(0)}},
		{FactText: "Bob left", CausalRelations: []extract.CausalRelation{rel(0), rel(1), rel(7)}},
	}
	b, err := ProcessExtractedFacts(facts, [][]float64{{0.5, 1}, {2, 3}, {0.1, 0.25}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b.RetainedIndexByOriginal, []int{0, -1, 1}) {
		t.Fatalf("retained %v", b.RetainedIndexByOriginal)
	}
	if len(b.Facts) != 2 || b.Facts[1].FactText != "Bob left" {
		t.Fatalf("facts %+v", b.Facts)
	}
	if !reflect.DeepEqual(b.Facts[1].CausalRelations, []extract.CausalRelation{rel(0)}) {
		t.Fatalf("relations %+v", b.Facts[1].CausalRelations)
	}
	if !reflect.DeepEqual(b.Embeddings, [][]float32{{0.5, 1}, {0.1, 0.25}}) {
		t.Fatalf("embeddings %v", b.Embeddings)
	}
	if _, err := ProcessExtractedFacts(facts, nil); err == nil || err.Error() != "Extracted facts/embeddings length mismatch: 3 facts, 0 embeddings" {
		t.Fatalf("mismatch error %v", err)
	}
}

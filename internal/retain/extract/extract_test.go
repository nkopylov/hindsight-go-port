package extract

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func mustLoads(t *testing.T, s string) any {
	t.Helper()
	v, err := pyjson.LoadsString(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestTemporalOffsetMicros(t *testing.T) {
	for i, want := range map[int]int64{0: 0, 1: 10000, 7: 70000, 29: 290000, 57: 570000, 100: 1000000, 12345: 123450000} {
		if got := TemporalOffsetMicros(i); got != want {
			t.Errorf("offset %d = %d, want %d", i, got, want)
		}
	}
}

func TestInferTemporalDate(t *testing.T) {
	ed := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2024, Month: 6, Day: 5, Hour: 10, Aware: true, OffsetUS: 7200e6}}
	for text, want := range map[string]string{
		"We met YESTERDAY":    "2024-06-04T00:00:00+02:00",
		"see you tonite":      "",
		"see you tonigt":      "2024-06-05T00:00:00+02:00",
		"éyesterday":          "",
		"next week and today": "2024-06-05T00:00:00+02:00",
	} {
		got, err := InferTemporalDate(text, &ed)
		if err != nil {
			t.Fatal(err)
		}
		if (got == nil && want != "") || (got != nil && *got != want) {
			t.Errorf("%q: got %v, want %q", text, got, want)
		}
	}
}

func TestParseFacts(t *testing.T) {
	raw := mustLoads(t, `[
		{"what": "Alice hiked", "when": "yesterday", "where": "N/A", "who": "Alice", "why": "fun", "fact_kind": "event",
		 "entities": ["Alice", {"text": "Bob"}, 2026, true]},
		{"what": "tired", "fact_type": "assistant", "causal_relations": [{"target_index": 0, "relation_type": "caused_by"}, {"target_index": 1, "relation_type": "caused_by"}]},
		{"text": "n/a"},
		{"wat": "x"},
		"junk"]`).([]any)
	ed := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2024, Month: 6, Day: 5, Hour: 10, Aware: true}}
	res, err := ParseFacts(raw, ParseOptions{Mode: "concise", Causal: true, EventDate: &ed, AllowFreeForm: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Facts) != 2 || !res.Malformed || len(res.DriftedKeys) != 1 || res.DriftedKeys[0] != "wat" {
		t.Fatalf("got %+v", res)
	}
	f := res.Facts[0]
	if f.Fact != "Alice hiked | When: yesterday | Involving: Alice | fun" || *f.OccurredStart != "2024-06-04T00:00:00+00:00" ||
		*f.OccurredEnd != *f.OccurredStart || len(f.Entities) != 3 {
		t.Errorf("fact 0: %+v", f)
	}
	if g := res.Facts[1]; g.FactType != "experience" || len(g.CausalRelations) != 1 || g.CausalRelations[0].TargetFactIndex != 0 {
		t.Errorf("fact 1: %+v", g)
	}

	_, err = ParseFacts(mustLoads(t, `[{"what": 5}]`).([]any), ParseOptions{Mode: "concise"})
	if e, ok := err.(*pyval.Exception); !ok || e.Msg != "sequence item 0: expected str instance, int found" {
		t.Errorf("non-str what: %v", err)
	}
}

func TestCollapseAndLabels(t *testing.T) {
	labels := mustLoads(t, `[{"key": "topic", "tag": true, "values": [{"value": "empathy"}]}]`)
	facts := []ExtractedFact{
		{FactText: "a", ChunkIndex: 0, Entities: []string{"topic:empathy"}, Tags: []string{"x"}},
		{FactText: "b", ChunkIndex: 0, Entities: []string{"Bob"}},
		{FactText: "c", ChunkIndex: 1},
	}
	chunks := []ChunkMetadata{{ChunkText: "one ⟦hs-att:0123456789ab⟧", ChunkIndex: 0}, {ChunkText: "two", ChunkIndex: 1}}
	out := CollapseToVerbatim(facts, chunks)
	if len(out) != 2 || out[0].FactText != "one [attachment]" || len(out[0].Entities) != 2 || out[0].AttachmentIDs[0] != "0123456789ab" {
		t.Fatalf("collapse: %+v", out)
	}
	if err := InjectLabelTags(out, labels); err != nil {
		t.Fatal(err)
	}
	if len(out[0].Tags) != 2 || out[0].Tags[1] != "topic:empathy" || len(facts[0].Tags) != 1 {
		t.Errorf("label tags: %+v", out[0].Tags)
	}
}

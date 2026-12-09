package pipeline

import (
	"errors"
	"reflect"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

func TestDropCommittedChunks(t *testing.T) {
	rel := func(target int) []extract.CausalRelation {
		return []extract.CausalRelation{{RelationType: "caused_by", TargetFactIndex: target}}
	}
	ext := []extract.ExtractedFact{
		{FactText: "a", ChunkIndex: 0},
		{FactText: "b", ChunkIndex: 1, CausalRelations: rel(0)},
		{FactText: "c", ChunkIndex: 2, CausalRelations: rel(0)},
		{FactText: "d", ChunkIndex: 2, CausalRelations: rel(2)},
	}
	proc := make([]store.ProcessedFact, len(ext))
	for i, f := range ext {
		proc[i] = store.ProcessedFact{FactText: f.FactText, CausalRelations: f.CausalRelations}
	}
	chunks := []extract.ChunkMetadata{{ChunkIndex: 0}, {ChunkIndex: 1}, {ChunkIndex: 2}}
	ph := &Phase1{
		Resolved: []entities.Resolved{{EntityID: "e0"}, {EntityID: "e1"}, {EntityID: "e2"}, {EntityID: "e3"}},
		EntityToUnit: []entities.UnitRef{
			{UnitID: "0", LocalIdx: 0}, {UnitID: "1", LocalIdx: 0}, {UnitID: "2", LocalIdx: 0}, {UnitID: "3", LocalIdx: 1},
		},
		UnitEntities: map[string][]string{"0": {"e0"}, "1": {"e1"}, "2": {"e2"}, "3": {"e3"}},
	}
	stats := &entities.Stats{}
	got := DropCommittedChunks(map[int]bool{1: true}, &chunks, &ext, &proc, ph, stats)

	if n := []int{chunks[0].ChunkIndex, chunks[1].ChunkIndex}; len(chunks) != 2 || !reflect.DeepEqual(n, []int{0, 2}) {
		t.Fatalf("chunks %+v", chunks)
	}
	var texts []string
	for _, f := range ext {
		texts = append(texts, f.FactText)
	}
	if !reflect.DeepEqual(texts, []string{"a", "c", "d"}) || len(proc) != 3 || proc[2].FactText != "d" {
		t.Fatalf("facts %v / %d processed", texts, len(proc))
	}
	if want := [][]extract.CausalRelation{{}, rel(0), rel(1)}; !reflect.DeepEqual([][]extract.CausalRelation{
		ext[0].CausalRelations, ext[1].CausalRelations, ext[2].CausalRelations}, want) ||
		!reflect.DeepEqual(proc[2].CausalRelations, rel(1)) {
		t.Errorf("causal relations %+v", ext)
	}
	var units, ids []string
	for i, r := range got.EntityToUnit {
		units, ids = append(units, r.UnitID), append(ids, got.Resolved[i].EntityID)
	}
	if !reflect.DeepEqual(units, []string{"0", "1", "2"}) || !reflect.DeepEqual(ids, []string{"e0", "e2", "e3"}) {
		t.Errorf("phase 1 units %v entities %v", units, ids)
	}
	if want := map[string][]string{"0": {"e0"}, "1": {"e2"}, "2": {"e3"}}; !reflect.DeepEqual(got.UnitEntities, want) {
		t.Errorf("unit entities %v", got.UnitEntities)
	}
}

func TestFactEntities(t *testing.T) {
	user := func(pairs ...string) []any {
		var out []any
		for i := 0; i < len(pairs); i += 2 {
			m := pyjson.NewOrderedMap()
			m.Set("text", pairs[i])
			if pairs[i+1] != "" {
				m.Set("type", pairs[i+1])
			}
			out = append(out, m)
		}
		return out
	}
	contents := []Content{
		{Entities: user("alice", "PERSON", "Moscow", ""), ResolveEntities: false},
		{Entities: []any{}, ResolveEntities: true},
	}
	facts := []store.ProcessedFact{
		{ContentIndex: 0, Entities: []store.EntityRef{{Name: "Alice"}, {Name: "garden"}}},
		{ContentIndex: 1, Entities: []store.EntityRef{{Name: "Bob"}}},
		{ContentIndex: 7},
	}
	got := FactEntities(facts, contents)
	want := [][]entities.Entity{
		{
			{Text: "Alice", Type: "CONCEPT", Resolve: false},
			{Text: "garden", Type: "CONCEPT", Resolve: true},
			{Text: "Moscow", Type: "CONCEPT", Resolve: false},
		},
		{{Text: "Bob", Type: "CONCEPT", Resolve: true}},
		{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestAssertAppendBaseUnchanged(t *testing.T) {
	str := func(s string) *string { return &s }
	cases := []struct {
		base, existing *string
		conflict       bool
	}{
		{nil, str("h1"), false},
		{str("h1"), nil, false},
		{str("h1"), str("h1"), false},
		{str("h1"), str("h2"), true},
		{str(AppendBaseAbsent), str("__pending__"), false},
		{str(AppendBaseAbsent), str("h1"), true},
	}
	for i, c := range cases {
		s := &stream{docID: "d", appendBaseHash: c.base}
		err := s.assertAppendBaseUnchanged(c.existing)
		var conflict *ConcurrentAppendConflictError
		if got := errors.As(err, &conflict); got != c.conflict {
			t.Errorf("case %d: conflict %v, want %v", i, got, c.conflict)
		}
		if c.conflict && err.Error() != "Document d was updated by a concurrent retain while this append was extracting" {
			t.Errorf("case %d: message %q", i, err)
		}
	}
}

func TestMapResultsToContents(t *testing.T) {
	facts := []store.ProcessedFact{{ContentIndex: 1}, {ContentIndex: -2}, {ContentIndex: 9}, {ContentIndex: 0}}
	got := MapResultsToContents(2, facts, []string{"u0", "u1", "u2", "u3"})
	if want := [][]string{{"u1", "u3"}, {"u0", "u2"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if got := MapResultsToContents(0, facts, []string{"u0", "u1", "u2", "u3"}); len(got) != 0 {
		t.Errorf("no contents: %v", got)
	}
}

func TestClassifyChunkDiff(t *testing.T) {
	h := func(s string) *string { return &s }
	stored := []pg.ExistingChunk{{ChunkIndex: 0, ContentHash: h("a")}, {ChunkIndex: 1, ContentHash: h("b")}, {ChunkIndex: 3, ContentHash: h("d")}}
	d := ClassifyChunkDiff(stored, []string{"a", "x", "c"})
	want := ChunkDiff{Unchanged: []int{0}, Changed: []int{1}, New: []int{2}, Removed: []int{3}}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("got %+v", d)
	}
}

func TestAttachmentFilenames(t *testing.T) {
	m := func(kv ...string) *pyjson.OrderedMap {
		o := pyjson.NewOrderedMap()
		for i := 0; i < len(kv); i += 2 {
			o.Set(kv[i], kv[i+1])
		}
		return o
	}
	got := attachmentFilenames([]Content{{AttachmentFilenames: m("x", "a.pdf", "y", "b.pdf")}, {}, {AttachmentFilenames: m("z", "c.pdf", "x", "d.pdf")}})
	if want := [][2]string{{"x", "d.pdf"}, {"y", "b.pdf"}, {"z", "c.pdf"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

package history

import (
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestSampleOf(t *testing.T) {
	ids := []string{"c", "a", "b", "a"}
	for i := range 120 {
		ids = append(ids, string(rune('d'+i%20))+string(rune('0'+i/20)))
	}
	s := SampleOf(ids)
	if s.Count != 123 || len(s.IDs) != MaxIDs || s.IDs[0] != "a" || s.IDs[1] != "b" {
		t.Fatalf("%d %d %v", s.Count, len(s.IDs), s.IDs[:3])
	}
	if e := SampleOf(nil); e.Count != 0 || len(e.IDs) != 0 {
		t.Fatalf("%+v", e)
	}
}

func TestEventToMap(t *testing.T) {
	clk := clock.NewFixed(time.Date(2026, 3, 1, 9, 0, 0, 400000000, time.UTC))
	e := NewEvent(clk, "doc/1", KindRetag)
	fact := "f1"
	e.FactID = &fact
	e.ObservationsRemoved = SampleOf([]string{"o2", "o1"})
	got, err := pyjson.Dumps(e.ToMap(), pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"document_id": "doc/1", "kind": "retag", "created_at": "2026-03-01T09:00:00.400000Z", "fact_id": "f1", ` +
		`"facts_added": 0, "facts_removed": 0, "observations_created": {"count": 0, "ids": []}, ` +
		`"observations_updated": {"count": 0, "ids": []}, "observations_removed": {"count": 2, "ids": ["o1", "o2"]}}`
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	plus1 := e
	plus1.CreatedAt = time.Date(2026, 3, 1, 9, 0, 0, 0, time.FixedZone("", 3600))
	if v, _ := plus1.ToMap().Get("created_at"); v != "2026-03-01T09:00:00+01:00" {
		t.Fatal(v)
	}
}

func TestChangesNilReceiverRecordsNothing(t *testing.T) {
	var c *ObservationChanges
	c.NoteRemoved("o", []string{"f"})
	c.NoteSwept("f")
	n := NewObservationChanges()
	n.NoteRemoved("o2", []string{"f2"})
	n.NoteRemoved("o1", []string{"f1"})
	n.NoteRemoved("o2", []string{"f3"})
	n.NoteSwept("f2", "f1", "f2")
	if ids := n.Removed.IDs(); len(ids) != 2 || ids[0] != "o2" {
		t.Fatal(ids)
	}
	if src, _ := n.Removed.Get("o2"); src[0] != "f3" {
		t.Fatal(src)
	}
	if s := n.SweptFactIDs(); len(s) != 2 || s[0] != "f1" {
		t.Fatal(s)
	}
}

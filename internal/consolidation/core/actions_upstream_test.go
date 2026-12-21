package core

import (
	"reflect"
	"testing"
)

// Ports of the to_actions tests of upstream tests/test_consolidation_fact_format.py (1.3.3).

var factPool = map[string]string{"o-port": "ledger-sink listens on port 8444.", "o-fav": "The user's favorite framework is Svelte."}

func factChange(oid, effect, text string) ObservationChange {
	return ObservationChange{ObservationID: oid, ObservationText: factPool[oid], Effect: effect, Text: text}
}

func factActions(t *testing.T, later [][2]string, facts ...FactDecision) *BatchActions {
	t.Helper()
	r := &FactBatchResponse{Facts: facts}
	r.ApplyValidators()
	var notes []FactNote
	for _, id := range []string{"f1", "f2", "f3"} {
		notes = append(notes, FactNote{id, id + ": Fact " + id + " says so"})
	}
	out, err := r.ToActions(factPool, notes, func(f, o string) bool {
		for _, p := range later {
			if p == [2]string{f, o} {
				return true
			}
		}
		return false
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type upd struct {
	id, text string
	sources  []string
}

func updates(a *BatchActions) []upd {
	out := []upd{}
	for _, u := range a.Updates {
		out = append(out, upd{u.ObservationID, u.Text, u.SourceFactIDs})
	}
	return out
}

func TestARepeatOfALaterObservationAddsNoEarlierState(t *testing.T) {
	a := factActions(t, [][2]string{{"f1", "o-fav"}},
		FactDecision{FactID: "f1", Kind: "lasting", Existing: []ObservationChange{factChange("o-fav", "repeats", "")}, Adds: "no", New: []string{"dup"}})
	if got := updates(a); !reflect.DeepEqual(got, []upd{{"o-fav", factPool["o-fav"], []string{"f1"}}}) || len(a.Creates) != 0 {
		t.Fatalf("updates %v creates %v", got, a.Creates)
	}
}

func TestAnOlderFactEndingALaterObservationLandsAsItsEarlierState(t *testing.T) {
	a := factActions(t, [][2]string{{"f1", "o-fav"}},
		FactDecision{FactID: "f1", Kind: "lasting", Existing: []ObservationChange{factChange("o-fav", "ends", "")}, Adds: "no"})
	if len(a.Updates) != 1 || a.Updates[0].Text != "The user's favorite framework is Svelte. (f1: Fact f1 says so)" {
		t.Fatalf("updates %v", updates(a))
	}
}

func TestAnOlderChangeNeverOverwritesALaterObservation(t *testing.T) {
	a := factActions(t, [][2]string{{"f1", "o-fav"}},
		FactDecision{FactID: "f1", Kind: "lasting", Existing: []ObservationChange{factChange("o-fav", "changes", "Fav is React.")}})
	want := []upd{{"o-fav", "The user's favorite framework is Svelte. (f1: Fact f1 says so)", []string{"f1"}}}
	if got := updates(a); !reflect.DeepEqual(got, want) {
		t.Fatalf("updates %v", got)
	}
}

func TestANewerChangeWithNoTextWritesNothingWhileAnOlderOneIsTheEarlierState(t *testing.T) {
	a := factActions(t, [][2]string{{"f2", "o-fav"}},
		FactDecision{FactID: "f1", Kind: "lasting", Existing: []ObservationChange{factChange("o-port", "changes", "")}, Adds: "no"},
		FactDecision{FactID: "f2", Kind: "lasting", Existing: []ObservationChange{factChange("o-fav", "changes", "")}, Adds: "no"})
	want := []upd{{"o-fav", "The user's favorite framework is Svelte. (f2: Fact f2 says so)", []string{"f2"}}}
	if got := updates(a); !reflect.DeepEqual(got, want) {
		t.Fatalf("updates %v", got)
	}
}

package graphmaint

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func TestResultDict(t *testing.T) {
	r := Result{RelinkUnitsProcessed: 3, RelinkLinksAdded: 41, EntitiesExamined: 7, OrphanEntitiesPruned: 2,
		StaleCooccurrencesPruned: 5}
	want := "{'relink_units_processed': 3, 'relink_links_added': 41, 'entities_examined': 7, " +
		"'orphan_entities_pruned': 2, 'stale_cooccurrences_pruned': 5, 'queues_drained': False}"
	if got := pyval.Repr(r.Dict()); got != want {
		t.Fatalf("repr:\n got %s\nwant %s", got, want)
	}
}

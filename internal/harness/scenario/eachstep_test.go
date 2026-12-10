package scenario

import (
	"maps"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

func TestSeenExpectations(t *testing.T) {
	sc, err := Parse([]byte(`name: x
corpus: smoke
steps:
  - wait_quiescent:
  - invariants:
      expect_violations: {queue_i9_parent_terminal: DV4-9}
  - invariants:
      expect_violations: {links_semantic_self_once: H-20}
`))
	if err != nil {
		t.Fatal(err)
	}
	rep := invariants.Report{Results: []invariants.Result{
		{Name: "links_semantic_self_once", Severity: invariants.Gate, Rows: 2},
		{Name: "queue_i9_parent_terminal", Severity: invariants.Gate},
		{Name: "obs_history_live", Severity: invariants.Gate, Rows: 1},
	}}
	got := seenExpectations(sc, rep)
	if want := map[string]string{"links_semantic_self_once": "H-20"}; !maps.Equal(got, want) {
		t.Fatalf("seenExpectations = %v, want %v", got, want)
	}
	if err := checkInvariants(rep, got); err == nil {
		t.Fatal("obs_history_live is expected by no step, yet passed")
	}
	rep.Results[2].Rows = 0
	if err := checkInvariants(rep, seenExpectations(sc, rep)); err != nil {
		t.Fatalf("an expected violation absent after a step must not fail it: %v", err)
	}
}

package pg

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
)

// TestParallelArmsEqualUnion runs the public recall corpus both ways: every arm, score and graph seed must be the same.
func TestParallelArmsEqualUnion(t *testing.T) {
	root := dbtest.RepoRoot()
	t.Setenv("HS_SNAPSHOT", "public-noindex")
	t.Setenv("HS_SNAPSHOT_URL", "")
	t.Setenv("HSRUN_SNAPSHOT_DIR", filepath.Join(root, "testdata", "recall", "fixtures"))
	p := openArmsPool(t, restoreSnapshot(t), nil)
	defer p.Close()
	s := New(fq.Names{Configured: "public"})
	encode := func(run *armsRun) string {
		if run.err != nil {
			t.Fatalf("%s: %v", run.c.ID, run.err)
		}
		raw, err := json.Marshal(map[string]any{
			"semantic": armsList(t, run.goComb.Semantic), "bm25": armsList(t, run.goComb.BM25),
			"graph": armsList(t, run.goComb.Graph), "temporal": armsList(t, run.goComb.Temporal),
			"temporal_nil": run.goComb.Temporal == nil, "seeds": graphCallsKey(run.goGrph),
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	found := map[string]int{}
	cases := armsCases(t, root, 1400)
	for i, c := range cases {
		window, fixed := c.Args["window"].([]string)
		if !fixed && c.Args["window"] != nil {
			window = armsWindows[i%len(armsWindows)][:]
		}
		union := &armsRun{c: c, py: armsAnswer{Window: window}}
		runGoArms(t, s, p, union, nil)
		parallel := &armsRun{c: c, py: armsAnswer{Window: window}, parallel: true}
		runGoArms(t, s, p, parallel, nil)
		if want, got := encode(union), encode(parallel); want != got {
			t.Fatalf("%s: the arms differ\nunion    %.2000s\nparallel %.2000s", c.ID, want, got)
		}
		found["semantic"] += len(union.goComb.Semantic)
		found["bm25"] += len(union.goComb.BM25)
		found["graph"] += len(union.goComb.Graph)
		found["temporal"] += len(union.goComb.Temporal)
	}
	t.Logf("%d cases, rows %v", len(cases), found)
	for _, arm := range []string{"semantic", "bm25", "graph", "temporal"} {
		if found[arm] == 0 {
			t.Errorf("no case has %s rows", arm)
		}
	}
}

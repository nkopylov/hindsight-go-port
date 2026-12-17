package handlers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

const recallGoldenMin = 150

type recallGoldenFile struct {
	Profile  string `json:"profile"`
	Snapshot string `json:"snapshot"`
	Cases    []struct {
		ID     string `json:"id"`
		Body   string `json:"body"`
		Status int    `json:"status"`
	} `json:"cases"`
}

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..")
}

// TestRecallHTTPGolden replays the recall answers recorded from the reference
// (tools/pyoracle/record_http.py) against the Go server on the same snapshot: status and body bytes
// must match. Without the snapshot archive it checks only the golden files' coverage.
func TestRecallHTTPGolden(t *testing.T) {
	root := repoRoot()
	files, err := filepath.Glob(filepath.Join(root, "testdata", "recall", "http", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no testdata/recall/http/*.json (record them: python3 -I tools/pyoracle/record_http.py)")
	}
	slices.Sort(files)
	golden := map[string]recallGoldenFile{}
	statuses := map[int]int{}
	ids := map[string]bool{}
	total := 0
	snapshot := ""
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var g recallGoldenFile
		if err := json.Unmarshal(raw, &g); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		golden[f] = g
		snapshot = g.Snapshot
		for _, c := range g.Cases {
			statuses[c.Status]++
			ids[c.ID] = true
		}
		total += len(g.Cases)
	}
	if total < recallGoldenMin {
		t.Errorf("%d recorded cases, want at least %d", total, recallGoldenMin)
	}
	for _, s := range []int{200, 400, 404, 422, 499, 500, 504} {
		if statuses[s] == 0 {
			t.Errorf("no recorded case answers %d (statuses %v)", s, statuses)
		}
	}
	for _, id := range []string{"http.rerank.absent", "http.rerank.null", "http.rerank.prune", "http.rerank.nulls"} {
		if !ids[id] {
			t.Errorf("no recorded case %s", id)
		}
	}
	if t.Failed() {
		return
	}

	archive, ok := snapshotArchive(t, root, snapshot)
	if !ok {
		t.Skipf("snapshot %s not in the cache (%s); golden coverage checked only", snapshot, archive)
	}
	bin := filepath.Join(t.TempDir(), "hsrun")
	build := exec.Command("go", "build", "-o", bin, "./cmd/hsrun")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/hsrun: %v\n%s", err, out)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			out := filepath.Join(root, "runs", "recall-golden", filepath.Base(f))
			args := []string{"recall-compare", "--golden", f, "--out", out}
			// The goldens were recorded on the Mac.
			if runtime.GOOS != "darwin" {
				args = append(args, "--cross-platform")
			}
			cmd := exec.Command(bin, args...)
			cmd.Dir = root
			msg, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("hsrun recall-compare --golden %s: %v\n%s", f, err, msg)
			}
			var rep struct {
				Requests int `json:"requests"`
			}
			raw, err := os.ReadFile(filepath.Join(out, "report.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &rep); err != nil {
				t.Fatal(err)
			}
			if rep.Requests != len(golden[f].Cases) {
				t.Fatalf("%d requests compared, %d recorded\n%s", rep.Requests, len(golden[f].Cases), msg)
			}
			t.Logf("%s", msg)
			_ = os.RemoveAll(out)
		})
	}
}

func snapshotArchive(t *testing.T, root, name string) (string, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "testdata", "recall", "fixtures", "snapshots.lock"))
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Snapshots map[string]struct {
			File string `json:"file"`
		} `json:"snapshots"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	e, ok := lock.Snapshots[name]
	if !ok {
		t.Fatalf("snapshots.lock has no snapshot %q", name)
	}
	dir := os.Getenv("HSRUN_SNAPSHOT_DIR")
	if dir == "" {
		dir = filepath.Join(root, "runs", "cache", "snapshots")
	}
	p := filepath.Join(dir, e.File)
	_, err = os.Stat(p)
	return p, err == nil
}

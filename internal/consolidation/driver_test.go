//go:build driver

package consolidation

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// snapshotScenarios maps a snapshot bank to the P4.3 scenario whose fixtures its requests hit.
var snapshotScenarios = map[string]string{
	"c01-hermes":     "C01-hermes-shared-append",
	"c02-combined":   "C02-combined-and-no-scopes",
	"c03-per-tag":    "C03-per-tag",
	"c04-combos":     "C04-all-combinations",
	"c05-globs":      "C05-explicit-glob-scopes",
	"c06-strategies": "C06-strategies",
}

func repoRoot(t *testing.T) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

type snapshotBatch struct {
	BankID              string           `json:"bank_id"`
	Memories            []map[string]any `json:"memories"`
	ObsTagsOverride     []string         `json:"obs_tags_override"`
	MarkConsolidatedIDs []string         `json:"mark_consolidated_ids"`
	Tables              []string         `json:"tables"`
}

// loadSQL replaces the database's rows with the snapshot's, triggers and foreign keys off.
func loadSQL(dir string, b snapshotBatch) string {
	var sb strings.Builder
	sb.WriteString("SET session_replication_role = replica;\n")
	sb.WriteString("TRUNCATE " + strings.Join(b.Tables, ", ") + " CASCADE;\n")
	for _, t := range b.Tables {
		path := filepath.Join(dir, t+".csv")
		if _, err := os.Stat(path); err != nil {
			continue
		}
		cols := readHeader(path)
		fmt.Fprintf(&sb, "COPY %s (%s) FROM '%s' WITH (FORMAT csv, HEADER true);\n", t, cols, strings.ReplaceAll(path, "'", "''"))
	}
	sb.WriteString("SET session_replication_role = origin;\n")
	return sb.String()
}

func readHeader(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	line, _, _ := strings.Cut(string(b), "\n")
	cols := strings.Split(strings.TrimRight(line, "\r"), ",")
	for i, c := range cols {
		cols[i] = `"` + strings.Trim(c, `"`) + `"`
	}
	return strings.Join(cols, ", ")
}

func batchStep(name string, b snapshotBatch) map[string]any {
	args := map[string]any{"bank_id": b.BankID, "memories": b.Memories, "obs_tags_override": b.ObsTagsOverride,
		"mark_consolidated_ids": b.MarkConsolidatedIDs}
	if b.ObsTagsOverride == nil {
		args["obs_tags_override"] = nil
	}
	return map[string]any{"name": name, "op": "consolidation_prepare_batch", "args": args, "dump": true}
}

func stepsFile(t *testing.T, root, bank string, only string, faults []map[string]any) map[string]any {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(root, "testdata", "consolidation", "snapshots", bank, "[0-9]*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no snapshots for %s", bank)
	}
	sort.Strings(dirs)
	var steps []map[string]any
	for _, dir := range dirs {
		n := filepath.Base(dir)
		if only != "" && n != only {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, "batch.json"))
		if err != nil {
			t.Fatal(err)
		}
		var b snapshotBatch
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, map[string]any{"name": "load-" + n, "op": "sql", "args": map[string]any{"sql": loadSQL(dir, b)}})
		steps = append(steps, batchStep("batch-"+n, b))
	}
	f := map[string]any{"name": "p420-" + bank, "session": snapshotScenarios[bank],
		"py_driver": "tools/oracle/consolidation_driver.py", "steps": steps}
	if faults != nil {
		f["faults"] = faults
		f["name"] = "p420-" + bank + "-reask"
	}
	return f
}

func hsrunBinary(t *testing.T, root string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "hsrun")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/hsrun")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build hsrun: %v\n%s", err, out)
	}
	return bin
}

func drive(t *testing.T, root, bin string, file map[string]any) {
	t.Helper()
	work := filepath.Join(root, "out", "p420-driver", file["name"].(string))
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	steps := filepath.Join(work, "steps.json")
	b, _ := json.MarshalIndent(file, "", "  ")
	if err := os.WriteFile(steps, b, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "drive", "--a", "python", "--b", "go", "--profile", "exact-queue-consol", "--mode", "replay",
		"--recordings", filepath.Join(root, "recordings"), "--corpus", "phase4/consolidation", "--steps", steps,
		"--out", filepath.Join(work, "run"))
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	tail := string(out)
	if i := strings.LastIndex(tail, "identical:"); i >= 0 {
		tail = tail[i:]
	}
	t.Logf("%s: %s", file["name"], strings.TrimSpace(tail))
	if err != nil || !strings.Contains(string(out), "identical: true, misses: 0") {
		t.Fatalf("drive %s: %v\n%s", file["name"], err, out)
	}
}

// TestDriverSnapshots runs each C01-C06 batch from its snapshot on Python and Go under hsreplay
// with the P4.3 fixtures: requests, results, SQL and dumps must agree.
func TestDriverSnapshots(t *testing.T) {
	root := repoRoot(t)
	bin := hsrunBinary(t, root)
	banks := make([]string, 0, len(snapshotScenarios))
	for b := range snapshotScenarios {
		banks = append(banks, b)
	}
	sort.Strings(banks)
	for _, bank := range banks {
		t.Run(bank, func(t *testing.T) { drive(t, root, bin, stepsFile(t, root, bank, "", nil)) })
	}
}

func chatBody(content string) string {
	b, _ := json.Marshal(map[string]any{"id": "chatcmpl-fault", "object": "chat.completion", "created": 0, "model": "fault",
		"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": content, "refusal": nil},
			"finish_reason": "stop", "logprobs": nil}},
		"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
	return string(b)
}

// TestDriverReask answers the first batch call with a reply of the wrong shape: both sides must send
// the same re-ask request.
func TestDriverReask(t *testing.T) {
	root := repoRoot(t)
	bin := hsrunBinary(t, root)
	headers := map[string]string{"content-type": "application/json"}
	faults := []map[string]any{
		{"name": "wrong-shape", "scope": "llm", "match": "WHAT AN OBSERVATION IS", "times": 1,
			"response": map[string]any{"status": 200, "headers": headers, "body": chatBody(`[{"facts": [], "deletes": []}, {"facts": []}]`)}},
		{"name": "reask-answer", "scope": "llm", "match": "did not match the schema", "times": 1,
			"response": map[string]any{"status": 200, "headers": headers, "body": chatBody(`{"facts": [], "deletes": []}`)}},
	}
	drive(t, root, bin, stepsFile(t, root, "c01-hermes", "02", faults))
}

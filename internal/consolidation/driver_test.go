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

func batchStep(name, op string, b snapshotBatch) map[string]any {
	args := map[string]any{"bank_id": b.BankID, "memories": b.Memories, "obs_tags_override": b.ObsTagsOverride,
		"mark_consolidated_ids": b.MarkConsolidatedIDs}
	if b.ObsTagsOverride == nil {
		args["obs_tags_override"] = nil
	}
	return map[string]any{"name": name, "op": op, "args": args, "dump": true}
}

func stepsFile(t *testing.T, root, bank string, only string, faults []map[string]any) map[string]any {
	t.Helper()
	return stepsFileOp(t, root, bank, only, faults, "consolidation_prepare_batch", "p420-", snapshotScenarios[bank])
}

func stepsFileOp(t *testing.T, root, bank, only string, faults []map[string]any, op, prefix, session string) map[string]any {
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
		steps = append(steps, batchStep("batch-"+n, op, b))
	}
	f := map[string]any{"name": prefix + bank, "session": session,
		"py_driver": "tools/oracle/consolidation_driver.py", "steps": steps}
	if faults != nil {
		f["faults"] = faults
		f["name"] = prefix + bank + "-reask"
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

// TestDriverProcess runs each C01-C06 and C08 batch whole, write transaction included, on Python
// and Go under hsreplay: results, SQL and the dumps after each batch (observations and their
// history among them) must agree.
func TestDriverProcess(t *testing.T) {
	root := repoRoot(t)
	bin := hsrunBinary(t, root)
	scenarios := map[string]string{"c08-momentary": "C08-momentary"}
	for b, s := range snapshotScenarios {
		scenarios[b] = s
	}
	banks := make([]string, 0, len(scenarios))
	for b := range scenarios {
		banks = append(banks, b)
	}
	sort.Strings(banks)
	// The C08 recording holds no consolidation answer for the momentary fact.
	momentary := []map[string]any{{"name": "momentary", "scope": "llm", "match": "eating a sandwich at his desk", "times": 1,
		"response": map[string]any{"status": 200, "headers": map[string]string{"content-type": "application/json"},
			"body": chatBody(`{"facts":[{"fact_id":"F1","about":"Oskar Lindgren","kind":"momentary","existing":[],` +
				`"adds":"no","new":[],"same_as_fact":null}],"deletes":[]}`)}}}
	for _, bank := range banks {
		t.Run(bank, func(t *testing.T) {
			var faults []map[string]any
			if bank == "c08-momentary" {
				faults = momentary
			}
			drive(t, root, bin, stepsFileOp(t, root, bank, "", faults, "consolidation_process_batch", "p421-", scenarios[bank]))
		})
	}
}

// TestDriverProcessWrites answers the batches that see an existing observation with replies that
// rewrite it (C02: update with history) or merge it away (C03: merge delete whose evidence is
// requeued, plus a create). The rewritten and created texts are the recorded creates, so their
// embeddings replay.
func TestDriverProcessWrites(t *testing.T) {
	root := repoRoot(t)
	bin := hsrunBinary(t, root)
	headers := map[string]string{"content-type": "application/json"}
	for _, c := range []struct{ bank, match, reply string }{
		{"c02-combined", `Ines Carvalho (mentioned_at=2026-03-02T08:00Z)\n  closest existing observations: O1`,
			`{"facts":[{"fact_id":"F1","about":"Ines Carvalho","kind":"lasting","existing":[{"observation_id":"O1",` +
				`"observation_about":"Ines Carvalho","effect":"changes","observation_text":"",` +
				`"text":"Ines Carvalho keeps the cargo bike in the courtyard shed behind the bakery."}],` +
				`"adds":"no","new":[],"same_as_fact":null}],"deletes":[]}`},
		{"c03-per-tag", `Kazimierz, Krakow (mentioned_at=2026-03-03T08:00Z)\n  closest existing observations: O1`,
			`{"facts":[{"fact_id":"F1","about":"Tomasz Wierzbicki","kind":"lasting","existing":[],"adds":"yes",` +
				`"new":["Tomasz Wierzbicki moved into a flat in the Kazimierz district of Krakow."],"same_as_fact":null}],` +
				`"deletes":[{"observation_id":"O1","merged_into":"O1","reason":"merged"}]}`},
	} {
		t.Run(c.bank, func(t *testing.T) {
			faults := []map[string]any{{"name": "write-reply", "scope": "llm", "match": c.match, "times": 1,
				"response": map[string]any{"status": 200, "headers": headers, "body": chatBody(c.reply)}}}
			f := stepsFileOp(t, root, c.bank, "", faults, "consolidation_process_batch", "p421-", snapshotScenarios[c.bank])
			f["name"] = "p421-" + c.bank + "-writes"
			drive(t, root, bin, f)
		})
	}
}

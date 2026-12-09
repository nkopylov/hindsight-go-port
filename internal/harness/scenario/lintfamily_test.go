package scenario

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTrigrams(t *testing.T) {
	got := Trigrams("Ab, c")
	want := []string{"  a", "  c", " ab", " c ", "ab "}
	if !slices.Equal(got, want) {
		t.Fatalf("Trigrams = %q, want %q", got, want)
	}
	if !slices.Equal(Trigrams("Ilse Marrow"), Trigrams("marrow, ILSE")) {
		t.Fatal("word order and case change the trigram set")
	}
	if slices.Equal(Trigrams("John Smith"), Trigrams("Jane Smith")) {
		t.Fatal("different names share a trigram set")
	}
}

func TestCapitalRuns(t *testing.T) {
	got := capitalRuns(`Yesterday Ilse Marrow met "Dorian" at the Old Mill, then Casimir Quint.`)
	want := []string{"Yesterday Ilse Marrow", "Dorian", "Old Mill", "Casimir Quint"}
	if !slices.Equal(got, want) {
		t.Fatalf("capitalRuns = %q, want %q", got, want)
	}
}

const foldOK = `
name: F1
tags: [fold]
steps:
  - restart_server: {env: {HINDSIGHT_API_WORKER_ENABLED: "false"}}
  - name: a1
    quiesce: false
    http: {method: POST, path: /v1/default/banks/b/memories, body: {items: [{content: x, timestamp: t, document_id: d, update_mode: append}], async: true}}
  - quiesce: false
    advance_clock: {by: 1m}
  - name: a2
    quiesce: false
    http: {method: POST, path: /v1/default/banks/b/memories, body: {items: [{content: y, timestamp: t, document_id: d, update_mode: append}], async: true}}
  - wait_quiescent:
  - name: pending
    http: {method: GET, path: /v1/default/banks/b/operations}
  - restart_server:
  - wait_quiescent:
  - dump:
  - invariants:
`

func TestLintFamilies(t *testing.T) {
	cases := []struct {
		name, doc string
		want      []string // substrings of the problems; nil: no problems
	}{
		{"fold ok", foldOK, nil},
		{"fold without the first wait", strings.Replace(foldOK, "  - wait_quiescent:\n  - name: pending", "  - name: pending", 1),
			[]string{"no wait_quiescent right after the appends"}},
		{"fold append quiesces", strings.Replace(foldOK, "  - name: a2\n    quiesce: false\n", "  - name: a2\n", 1),
			[]string{"step 04-a2 waits for quiescence"}},
		{"fold one append", strings.Replace(foldOK, "document_id: d, update_mode: append}], async: true}}\n  - wait", "document_id: d}], async: true}}\n  - wait", 1),
			[]string{"step 04-a2 retains, but not as an async append", "1 appends after the worker-off restart"}},
		{"fold restart keeps worker off", strings.Replace(foldOK, "  - restart_server:\n  - wait_quiescent:", "  - restart_server: {env: {HINDSIGHT_API_WORKER_ENABLED: \"false\"}}\n  - wait_quiescent:", 1),
			[]string{"no restart_server with the worker on"}},
		{"fold no dump", strings.Replace(foldOK, "  - dump:\n", "", 1), []string{"no dump after the worker-on restart"}},
		{"webhook ok", `
name: W1
tags: [webhook, sync]
steps:
  - restart_server: {env: {HINDSIGHT_API_WORKER_ENABLED: "false", HINDSIGHT_API_WEBHOOK_URL: "${webhook_url}", HINDSIGHT_API_WEBHOOK_ALLOWED_HOSTS: "127.0.0.1"}}
  - http: {method: POST, path: /v1/default/banks/w/memories, body: {items: [{content: x, timestamp: t, document_id: d}], async: false}}
  - dump:
`, nil},
		{"webhook broken", `
name: W2
tags: [webhook]
steps:
  - restart_server: {env: {HINDSIGHT_API_WORKER_ENABLED: "false"}}
  - name: r
    http: {method: POST, path: /v1/default/banks/w/memories, body: {items: [{content: x, timestamp: t, document_id: d}], async: true}}
  - restart_server:
`, []string{"sets no HINDSIGHT_API_WEBHOOK_URL", "WEBHOOK_ALLOWED_HOSTS=127.0.0.1", "step 02-r retains with async: true",
			"step 03-restart_server starts the server with the worker on"}},
		{"webhook untagged", `
steps:
  - restart_server: {env: {HINDSIGHT_API_WORKER_ENABLED: "false", HINDSIGHT_API_WEBHOOK_URL: "${webhook_url}"}}
`, []string{"without the webhook tag"}},
		{"sync broken", `
tags: [sync]
steps:
  - name: r
    http: {method: POST, path: /v1/default/banks/w/memories, body: {items: [{content: x, timestamp: t}], async: true}}
`, []string{"sync: step 01-r retains with async: true"}},
		{"entity tie", `
steps:
  - http: {method: POST, path: /v1/default/banks/e/memories, body: {items: [{content: "Ilse Marrow came.", entities: [{text: "Marrow, Ilse"}]}]}}
  - http: {method: POST, path: /v1/default/banks/f/memories, body: {items: [{content: "Ilse Marrow came."}]}}
`, []string{`bank e has names with equal trigram sets: ["Ilse Marrow" "Marrow, Ilse"]`}},
		{"entity tie tagged", `
tags: [entity-tie]
steps:
  - http: {method: POST, path: /v1/default/banks/e/memories, body: {items: [{content: "Ilse Marrow came.", entities: [{text: "Marrow, Ilse"}]}]}}
`, nil},
		{"entity tie tagged, none", `
tags: [entity-tie]
steps:
  - http: {method: POST, path: /v1/default/banks/e/memories, body: {items: [{content: "Ilse Marrow came."}]}}
`, []string{"tagged, but no bank has names with equal trigram sets"}},
	}
	for _, c := range cases {
		sc, err := Parse([]byte(c.doc))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := lintFamilies(sc)
		all := strings.Join(got, "\n")
		if c.want == nil && len(got) > 0 {
			t.Errorf("%s: unexpected problems:\n%s", c.name, all)
		}
		for _, w := range c.want {
			if !strings.Contains(all, w) {
				t.Errorf("%s: missing %q in:\n%s", c.name, w, all)
			}
		}
	}
	if _, err := Parse([]byte("tags: [nope]\nsteps:\n  - dump:\n")); err == nil || !strings.Contains(err.Error(), `tag "nope"`) {
		t.Errorf("unknown tag: err = %v", err)
	}
}

func TestRepoCorpusLint(t *testing.T) {
	rep, err := Lint("../../../corpus/retain")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rep.Problems {
		t.Error(p)
	}
	if rep.Dir != "retain" || rep.Dirs["retain"] < MinScenarios["retain"] {
		t.Errorf("Dir %q, %d retain scenarios", rep.Dir, rep.Dirs["retain"])
	}
}

func TestLintCorpusDir(t *testing.T) {
	root := t.TempDir()
	for rel, s := range map[string]string{
		"README.md":                  "## Coverage\n\n| Row | Scenario |\n|---|---|\n| one | R01 |\n",
		"sdk-bodies/.keep":           "",
		"retain/R01-x.yaml":          "name: R01-x\ncorpus: retain\nsteps:\n  - invariants:\n",
		"synthetic/S90-y.yaml":       "name: S90-y\ncorpus: synthetic\nsteps:\n  - invariants:\n",
		"synthetic/S91-z.yaml":       "name: S91-z\ncorpus: synthetic\nsteps:\n  - invariants:\n",
		"retain/sub/R02-nested.yaml": "name: R02-nested\ncorpus: retain\nsteps:\n  - invariants:\n",
	} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := Lint(filepath.Join(root, "retain"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Dir != "retain" || rep.Dirs["retain"] != 2 || rep.Dirs["synthetic"] != 2 || rep.Scenarios != 4 {
		t.Fatalf("Dir %q Dirs %v Scenarios %d", rep.Dir, rep.Dirs, rep.Scenarios)
	}
	var probs []string
	for _, p := range rep.Problems {
		probs = append(probs, p.String())
	}
	if all := strings.Join(probs, "\n"); !strings.Contains(all, "2 scenarios, want >= 40") {
		t.Errorf("no minimum-count problem in:\n%s", all)
	}
}

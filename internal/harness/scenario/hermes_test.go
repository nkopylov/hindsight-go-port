package scenario

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Expected strings are CPython 3.12 json.dumps outputs.
func TestPyEscape(t *testing.T) {
	in := "Grüße \"x\" \\ \n\t\x01\x7f é 😀 \u2028 Ёлка <a&b>"
	for _, c := range []struct {
		ascii bool
		want  string
	}{
		{true, `Gr\u00fc\u00dfe \"x\" \\ \n\t\u0001\u007f \u00e9 \ud83d\ude00 \u2028 \u0401\u043b\u043a\u0430 <a&b>`},
		{false, "Grüße \\\"x\\\" \\\\ \\n\\t\\u0001\x7f é 😀 \u2028 Ёлка <a&b>"},
	} {
		var b bytes.Buffer
		pyEscape(&b, in, c.ascii)
		if b.String() != c.want {
			t.Errorf("ensure_ascii=%t:\n got %s\nwant %s", c.ascii, b.String(), c.want)
		}
	}
}

func TestPyDumps(t *testing.T) {
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(`[{role: user, content: "Ёлка \"q\"", n: 1, b: true, z: null}]`), &n); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := pyDumps(&b, n.Content[0], false); err != nil {
		t.Fatal(err)
	}
	if want := `[{"role": "user", "content": "Ёлка \"q\"", "n": 1, "b": true, "z": null}]`; b.String() != want {
		t.Errorf("got  %s\nwant %s", b.String(), want)
	}
}

func TestHermesStepFill(t *testing.T) {
	sc, err := Parse([]byte(`
steps:
  - name: turn
    inject_error: {endpoint: embeddings, status: 500, times: 1}
    lint_allow: [duplicate_text]
    hermes:
      call: retain-turn-append
      args:
        bank: b1
        content: [{role: user, content: "Grüße"}]
`))
	if err != nil {
		t.Fatal(err)
	}
	st := sc.Steps[0]
	if st.Kind != KindHermes || st.Inject.Times != 1 || st.LintAllow[0] != "duplicate_text" || !st.Mutating() {
		t.Fatalf("%+v", st)
	}
	body := `{"items": [{"content": "__hs_content__"}], "bank": "__hs_bank__"}`
	tmpl := &Template{Call: "retain-turn-append", Method: "POST", Path: "/v1/default/banks/__hs_bank__/memories",
		Body: &body, Fields: []string{"bank", "content"}}
	args, err := st.Hermes.HermesArgs()
	if err != nil {
		t.Fatal(err)
	}
	method, path, got, err := tmpl.Request(args)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"items": [{"content": "[{\"role\": \"user\", \"content\": \"Gr\u00fc\u00dfe\"}]"}], "bank": "b1"}`
	if method != "POST" || path != "/v1/default/banks/b1/memories" || string(got) != want {
		t.Fatalf("%s %s\n got %s\nwant %s", method, path, got, want)
	}
	if _, _, _, err := tmpl.Request(map[string]string{"bank": "b1"}); err == nil || !strings.Contains(err.Error(), "missing args [content]") {
		t.Fatalf("missing arg: %v", err)
	}
	if _, err := Parse([]byte("steps:\n  - hermes: {call: recall, args: {bank: \"${x}\"}}\n")); err == nil {
		t.Fatal("${var} in hermes args accepted")
	}
	if _, err := Parse([]byte("steps:\n  - inject_error: {endpoint: chat, status: 200, times: 1}\n    dump:\n")); err == nil {
		t.Fatal("inject_error status 200 accepted")
	}
}

func TestLintRules(t *testing.T) {
	root := t.TempDir()
	write := func(rel, s string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("README.md", "## Coverage\n\n| Row | Scenario |\n|---|---|\n| one | S90 |\n| two | S99 |\n")
	write("synthetic/S90.yaml", `
name: S90-x
corpus: synthetic
steps:
  - name: batch
    http: {method: POST, path: /v1/default/banks/b90/memories, body: {items: [{content: a, timestamp: "2026-01-01T00:00:00Z"}, {content: b}]}}
  - name: again
    lint_allow: [duplicate_text, no_types]
    http: {method: POST, path: /v1/default/banks/b90/memories, body: {items: [{content: a, timestamp: "2026-01-01T00:00:00Z", document_id: d}]}}
  - name: recall
    http: {method: POST, path: /v1/default/banks/b90/memories/recall, body: {query: q}}
`)
	write("queries/q.yaml", "min_queries: 2\nqueries:\n  - {id: q1, lang: fr, scenario: S90-x, bank: nope, query: q, types: [world]}\n")
	for lint, want := range map[string]bool{"duplicate_text": true, "duplicate_text, no_event_date": false} {
		sc, err := Parse([]byte("name: S\nsteps:\n  - {name: r, lint_allow: [" + lint + "], http: {method: POST, path: /v1/default/banks/b/memories}}\n"))
		if err != nil || sc.ExplicitEventDates() != want {
			t.Errorf("ExplicitEventDates with lint_allow [%s]: %v, want %t", lint, err, want)
		}
	}
	rep, err := Lint(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range rep.Problems {
		got = append(got, p.String())
	}
	all := strings.Join(got, "\n")
	for _, want := range []string{
		"01-batch: multi_item:",
		"01-batch: no_event_date:",
		"02-again: lint_allow \"no_types\": the step does not break this rule",
		"03-recall: no_types:",
		"03-recall: no_query_timestamp:",
		"1 queries, want >= 2",
		"q1: lang \"fr\"",
		"q1: bank \"nope\" is not retained into by scenario S90-x",
		"q1: no_query_timestamp",
		"coverage table names S99",
		"S90.yaml: the last step must be invariants",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing problem %q in:\n%s", want, all)
		}
	}
	if strings.Contains(all, "02-again: duplicate_text") {
		t.Errorf("exempted duplicate reported:\n%s", all)
	}
}

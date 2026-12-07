package scenario

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecallSetSteps(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pub := write("pub.yaml", `queries:
  - {id: ru-01, scenario: S10-ru, bank: s10-ru, query: "Где?", types: [world], query_timestamp: "2026-03-01T10:00:00+01:00"}
  - {id: de-01, scenario: S11-de, bank: s11-de, query: "Wo?"}
`)
	priv := write("priv.yaml", `bank_id: family
defaults: {types: [observation, world], budget: mid, max_tokens: 4096}
queries:
  - {id: "f/1", query: "q1", max_tokens: 600, kind: fact}
`)
	qf, err := LoadRecallSet(pub)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := qf.Steps("S10-ru", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || steps[0].Name != "07-q-ru-01" || steps[0].HTTP.Path != "/v1/default/banks/s10-ru/memories/recall" {
		t.Fatalf("steps = %+v", steps)
	}
	body, err := nodeJSON(steps[0].HTTP.Body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"query":"Где?","types":["world"],"query_timestamp":"2026-03-01T10:00:00+01:00"}`; string(body) != want {
		t.Fatalf("body %s, want %s", body, want)
	}

	qf, err = LoadRecallSet(priv)
	if err != nil {
		t.Fatal(err)
	}
	steps, err = qf.Steps("F01-family-rebuild", 3)
	if err != nil {
		t.Fatal(err)
	}
	body, err = nodeJSON(steps[0].HTTP.Body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].Name != "03-q-f_1" || steps[0].HTTP.Path != "/v1/default/banks/family/memories/recall" {
		t.Fatalf("step %+v", steps[0])
	}
	if want := `{"query":"q1","types":["observation","world"],"budget":"mid","max_tokens":600}`; string(body) != want {
		t.Fatalf("body %s, want %s", body, want)
	}
}

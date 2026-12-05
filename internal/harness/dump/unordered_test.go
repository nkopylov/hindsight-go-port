package dump

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestUnorderedJSONLists(t *testing.T) {
	cfg, err := ParseConfig([]byte(`version: 1
unordered_json_lists:
  - {key: observations_created.ids, reason: random UUID order}
  - {key: results.entities, reason: no ORDER BY}
tables: {a: {policy: exact}}
`))
	if err != nil {
		t.Fatal(err)
	}
	a, b := "aaaaaaaa-0000-4000-8000-000000000000", "bbbbbbbb-0000-4000-8000-000000000000"
	labels := map[string]string{a: "OBS2", b: "OBS1"}
	norm := func(body string) map[string]any {
		v, err := NormalizeResponse([]byte(body), labels, time.Time{}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return v.(map[string]any)
	}
	tmpl := `{"observations_created":{"count":2,"ids":["X","Y"]},"other":{"ids":["A","B"]},"results":[{"entities":["E1","E2"]}]}`
	x := norm(strings.NewReplacer("X", a, "Y", b, "A", a, "B", b, "E1", "Berlin", "E2", "Alice").Replace(tmpl))
	y := norm(strings.NewReplacer("X", b, "Y", a, "A", a, "B", b, "E1", "Alice", "E2", "Berlin").Replace(tmpl))
	if !reflect.DeepEqual(x, y) {
		t.Fatalf("unordered list order leaks: %v vs %v", x, y)
	}
	if got := x["observations_created"].(map[string]any)["ids"]; !reflect.DeepEqual(got, []any{"OBS1", "OBS2"}) {
		t.Errorf("ids = %v", got)
	}
	if got := x["results"].([]any)[0].(map[string]any)["entities"]; !reflect.DeepEqual(got, []any{"Alice", "Berlin"}) {
		t.Errorf("entities = %v", got)
	}
	if got := x["other"].(map[string]any)["ids"]; !reflect.DeepEqual(got, []any{"OBS2", "OBS1"}) {
		t.Errorf("unlisted key reordered: %v", got)
	}
	if _, err := ParseConfig([]byte("version: 1\nunordered_json_lists: [{key: ids, reason: r}]\ntables: {a: {policy: exact}}\n")); err == nil {
		t.Error("key without parent accepted")
	}
}

func TestHexIDsLabelled(t *testing.T) {
	cfg := &Config{Version: 1}
	known := "0e9f892d-84c5-4b9e-8704-ef2a699c714a"
	labels := map[string]string{known: "OP3"}
	body := `{"a":"0e9f892d84c54b9e8704ef2a699c714a","b":"5dd53c3778fc44ae97c9e96753e3aa11","c":"mm-5dd53c3778fc44ae97c9e96753e3aa11",` +
		`"d":"x5dd53c3778fc44ae97c9e96753e3aa11","e":"` + strings.Repeat("ab", 32) + `"}`
	v, err := NormalizeResponse([]byte(body), labels, time.Time{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	want := map[string]any{"a": "OP3", "b": "U?1", "c": "U?2", "d": "x5dd53c3778fc44ae97c9e96753e3aa11", "e": strings.Repeat("ab", 32)}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("got %v, want %v", m, want)
	}
}

func TestUnorderedJSONListsColumnParent(t *testing.T) {
	cfg, err := ParseConfig([]byte(`version: 1
unordered_json_lists:
  - {key: result_metadata.document_events, reason: write order of concurrent batches}
tables: {a: {policy: exact}}
`))
	if err != nil {
		t.Fatal(err)
	}
	tb := &table{name: "a", pol: cfg.Tables["a"], cols: []column{{name: "result_metadata", kind: kJSON}}}
	render := func(docs ...string) any {
		evs := make([]any, len(docs))
		for i, d := range docs {
			evs[i] = map[string]any{"document_id": d}
		}
		r := &renderer{cfg: cfg, ids: func(k string) string { return k }}
		out := renderRow(r, tb, row{"result_metadata": jsonValue{map[string]any{"document_events": evs}}}, "")
		return out["result_metadata"]
	}
	if x, y := render("d1", "d2"), render("d2", "d1"); !reflect.DeepEqual(x, y) {
		t.Errorf("column-level unordered list order leaks: %v vs %v", x, y)
	}
}

func TestUnorderedJSONListsCappedSample(t *testing.T) {
	cfg, err := ParseConfig([]byte(`version: 1
unordered_json_lists:
  - {key: observations_created.ids, total: count, reason: capped sample in random UUID order}
tables: {a: {policy: exact}}
`))
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := "aaaaaaaa-0000-4000-8000-000000000000", "bbbbbbbb-0000-4000-8000-000000000000", "cccccccc-0000-4000-8000-000000000000"
	labels := map[string]string{a: "OBS1", b: "OBS2", c: "OBS3"}
	norm := func(body string) any {
		v, err := NormalizeResponse([]byte(body), labels, time.Time{}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return v.(map[string]any)["observations_created"].(map[string]any)["ids"]
	}
	x := norm(`{"observations_created":{"count":3,"ids":["` + a + `","` + b + `"]}}`)
	y := norm(`{"observations_created":{"count":3,"ids":["` + c + `","` + a + `"]}}`)
	if !reflect.DeepEqual(x, []any{"?", "?"}) || !reflect.DeepEqual(x, y) {
		t.Errorf("capped sample: %v vs %v", x, y)
	}
	if got := norm(`{"observations_created":{"count":2,"ids":["` + b + `","` + a + `"]}}`); !reflect.DeepEqual(got, []any{"OBS1", "OBS2"}) {
		t.Errorf("full list = %v", got)
	}
	gone := "dddddddd-0000-4000-8000-000000000000"
	if got := norm(`{"observations_created":{"count":2,"ids":["` + gone + `","` + a + `"]}}`); !reflect.DeepEqual(got, []any{"OBS1", "U?"}) {
		t.Errorf("list with a gone id = %v", got)
	}
}

func TestUnorderedArrays(t *testing.T) {
	cfg, err := ParseConfig([]byte(`version: 1
tables:
  a:
    policy: exact
    unordered_arrays:
      - {column: source_memory_ids, reason: array_agg(DISTINCT) orders by random UUID value}
`))
	if err != nil {
		t.Fatal(err)
	}
	tb := &table{name: "a", pol: cfg.Tables["a"], cols: []column{{name: "source_memory_ids", kind: kTextArray}, {name: "tags", kind: kTextArray}}}
	x, y, g1, g2 := "aaaaaaaa-0000-4000-8000-000000000000", "bbbbbbbb-0000-4000-8000-000000000000",
		"cccccccc-0000-4000-8000-000000000000", "dddddddd-0000-4000-8000-000000000000"
	labels := map[string]string{x: "MU2", y: "MU10", g1: "U?1", g2: "U?2"}
	render := func(ids ...string) map[string]any {
		arr := make([]*string, len(ids))
		for i := range ids {
			arr[i] = &ids[i]
		}
		r := &renderer{cfg: cfg, ids: func(k string) string { return labels[k] }}
		return renderRow(r, tb, row{"source_memory_ids": arr, "tags": []*string{&ids[0], &ids[1]}}, "")
	}
	a, b := render(x, y, g1, g2), render(g2, y, x, g1)
	if !reflect.DeepEqual(a["source_memory_ids"], b["source_memory_ids"]) {
		t.Errorf("unordered array order leaks: %v vs %v", a["source_memory_ids"], b["source_memory_ids"])
	}
	if want := []any{"MU10", "MU2", "U?", "U?"}; !reflect.DeepEqual(a["source_memory_ids"], want) {
		t.Errorf("source_memory_ids = %v, want %v", a["source_memory_ids"], want)
	}
	if want := []any{"MU2", "MU10"}; !reflect.DeepEqual(a["tags"], want) {
		t.Errorf("unlisted array column reordered: %v", a["tags"])
	}
	if _, err := ParseConfig([]byte("version: 1\ntables: {a: {policy: exact, unordered_arrays: [{column: c}]}}\n")); err == nil {
		t.Error("unordered_arrays entry without reason accepted")
	}
}

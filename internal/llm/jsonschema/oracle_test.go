//go:build oracle

package jsonschema

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	keyPool = []string{
		"topic", "Topic", "x", "X", "xY", "xy", "a b", "default", "properties", "$ref", "minimum", "ß", "straße_ǆx",
		"1a", "", "labels", "Labels", "a.b", "a,b", "a[b]", "k:v", "Ünï", "_x", "model_config", "model_dump",
		"model_fields", "title", "description", "examples", "enum", "b1", "b", "1", "entity", "ǆ", "ŉ", "a\x00b", "model_validate_json", "x y",
	}
	typePool  = []string{"value", "multi-values", "text", "multi-text", "map"}
	valuePool = []string{"a", "b", "a", "", "x y", "#/$defs/Labels", "Ünï «q»", "caused_by"}
	descPool  = []string{"", "d", "Описание «q» \"x\"", "<b>&</b>"}
	modePool  = []string{"concise", "verbose", "verbatim", "custom", "chunks", ""}
)

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func genValues(r *rand.Rand) []any {
	out := make([]any, r.IntN(4))
	for i := range out {
		v := pyjson.NewOrderedMap()
		v.Set("value", pick(r, valuePool))
		if r.IntN(2) == 0 {
			v.Set("description", pick(r, descPool))
		}
		out[i] = v
	}
	return out
}

func genFields(r *rand.Rand, depth int) *pyjson.OrderedMap {
	fs := pyjson.NewOrderedMap()
	for range r.IntN(4) {
		f := pyjson.NewOrderedMap()
		typ := pick(r, typePool)
		if depth >= 2 && typ == "map" {
			typ = "text"
		}
		if r.IntN(5) > 0 {
			f.Set("type", typ)
		}
		if r.IntN(2) == 0 {
			f.Set("description", pick(r, descPool))
		}
		if typ == "value" || typ == "multi-values" || r.IntN(4) == 0 {
			f.Set("values", genValues(r))
		}
		if typ == "map" {
			f.Set("fields", genFields(r, depth+1))
		}
		fs.Set(pick(r, keyPool), f)
	}
	return fs
}

func genLabels(r *rand.Rand) any {
	if r.IntN(4) == 0 {
		return nil
	}
	groups := make([]any, r.IntN(5))
	for i := range groups {
		g := pyjson.NewOrderedMap()
		g.Set("key", pick(r, keyPool))
		typ := pick(r, typePool)
		g.Set("type", typ)
		if r.IntN(2) == 0 {
			g.Set("description", pick(r, descPool))
		}
		if r.IntN(3) == 0 {
			g.Set("optional", r.IntN(2) == 0)
		}
		if typ == "value" || typ == "multi-values" || r.IntN(4) == 0 {
			g.Set("values", genValues(r))
		}
		if typ == "map" || r.IntN(5) == 0 {
			g.Set("fields", genFields(r, 0))
		}
		groups[i] = g
	}
	if r.IntN(3) == 0 {
		w := pyjson.NewOrderedMap()
		w.Set("attributes", groups)
		return w
	}
	return groups
}

type texts struct {
	Name     string `json:"name"`
	Strict   string `json:"strict"`
	Provider string `json:"provider"`
}

func TestOracleRetain(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	type tc struct {
		cfg    RetainConfig
		labels string
	}
	var cases []tc
	var calls []oracle.BatchCall
	for range oracletest.N() {
		labels := genLabels(r)
		text, err := pyjson.Dumps(labels, pyjson.Options{})
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := pyjson.LoadsString(text)
		if err != nil {
			t.Fatal(err)
		}
		lc, err := entitylabels.Parse(parsed)
		if err != nil {
			t.Fatal(err)
		}
		cfg := RetainConfig{Mode: pick(r, modePool), CausalLinks: r.IntN(2) == 0, StringPattern: r.IntN(2) == 0,
			OptionalDimensions: r.IntN(2) == 0, EntityLabels: lc, EntitiesAllowFreeForm: r.IntN(2) == 0}
		cases = append(cases, tc{cfg, text})
		calls = append(calls, oracle.BatchCall{Fn: "jsonschema.retain", Args: map[string]any{
			"mode": cfg.Mode, "causal": cfg.CausalLinks, "pattern": cfg.StringPattern, "optdims": cfg.OptionalDimensions,
			"free_form": cfg.EntitiesAllowFreeForm, "entity_labels": json.RawMessage(text)}})
	}
	res, err := pool.CallMany(context.Background(), calls, 64)
	if err != nil {
		t.Fatal(err)
	}
	bad, errs := 0, 0
	for i, rr := range res {
		c := cases[i]
		got, gerr := Retain(c.cfg)
		if oe := rr.Err; oe != nil {
			errs++
			if gerr == nil || !strings.HasPrefix(gerr.Error(), oe.Class+":") {
				bad++
				t.Errorf("labels %s: python %s: %s, go %v", c.labels, oe.Class, oe.Msg, gerr)
			}
			continue
		}
		var want texts
		if err := json.Unmarshal(rr.Raw, &want); err != nil {
			t.Fatal(err)
		}
		switch {
		case gerr != nil:
			t.Errorf("labels %s: go error %v", c.labels, gerr)
		case got.FormatName() != want.Name:
			t.Errorf("labels %s: name %q, python %q", c.labels, got.FormatName(), want.Name)
		case got.ProviderText() != want.Provider:
			t.Errorf("labels %s %+v: provider differs\n%s", c.labels, c.cfg, firstDiff(got.ProviderText(), want.Provider))
		case got.StrictText() != want.Strict:
			t.Errorf("labels %s %+v: strict differs\n%s", c.labels, c.cfg, firstDiff(got.StrictText(), want.Strict))
		default:
			continue
		}
		if bad++; bad > 10 {
			t.Fatal("too many mismatches")
		}
	}
	t.Logf("target jsonschema.retain: %d cases (%d Python errors), %d mismatches", len(cases), errs, bad)
}

func TestOracleConsolidationFacts(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	var ids [][]string
	var calls []oracle.BatchCall
	for range min(oracletest.N(), 200) {
		n := r.IntN(12)
		x := make([]string, n)
		for i := range x {
			x[i] = pick(r, []string{"F1", "F2", "a1b2c3d4", "Ünï", "", "x\"y"})
		}
		ids = append(ids, x)
		calls = append(calls, oracle.BatchCall{Fn: "jsonschema.consolidation_facts", Args: map[string]any{"fact_ids": x}})
	}
	res, err := pool.CallMany(context.Background(), calls, 64)
	if err != nil {
		t.Fatal(err)
	}
	for i, rr := range res {
		if rr.Err != nil {
			t.Fatal(rr.Err)
		}
		var want texts
		if err := json.Unmarshal(rr.Raw, &want); err != nil {
			t.Fatal(err)
		}
		got := ConsolidationFacts(ids[i])
		if got.FormatName() != want.Name || got.ProviderText() != want.Provider || got.StrictText() != want.Strict {
			t.Errorf("fact ids %q differ", ids[i])
		}
	}
}

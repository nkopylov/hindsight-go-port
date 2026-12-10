//go:build oracle

package jsonschema

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"regexp"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	structNames = []string{"summary", "crops", "name", "season", "a", "b", "a_b", "b1", "x_1", "1", "2nd", "_x", "_",
		"__x__", "Topic", "two words", "ß", "Ünï", "", "item", "Item", "aItem", "a_bItem", "json", "copy", "schema",
		"model_x", "x\x00"}
	structRareNames = []string{"model_config", "__root__", "model_dump", "model_dump_json", "model_validate",
		"model_validate_json", "model_validate_strings"}
	structTypes = []any{"string", "integer", "number", "boolean", "object", "array", "null", nil, []any{"string", "null"}, 3}
	descs       = []any{"", "d", "Описание «q»"}
	addrRE      = regexp.MustCompile(`0x[0-9a-f]+`)
)

// genStructSchema makes a caller schema. Top-level property schemas are always objects: the
// prompt rejects any other before the model sees it (prompts/reflect StructuredOutputMessages).
func genStructSchema(r *rand.Rand, depth int, top bool) any {
	if depth > 1 && r.IntN(25) == 0 {
		return pick(r, []any{"x", 1, []any{}, nil})
	}
	s := pyjson.NewOrderedMap()
	typ := pick(r, structTypes)
	if top {
		typ = "object"
	}
	if depth >= 3 && (typ == "object" || typ == "array") {
		typ = "string"
	}
	if typ != nil || top {
		s.Set("type", typ)
	}
	if r.IntN(3) == 0 {
		s.Set("description", pick(r, descs))
	}
	switch typ {
	case "object":
		n := r.IntN(4)
		if top {
			n++
		}
		props := pyjson.NewOrderedMap()
		var names []string
		for range n {
			name := pick(r, structNames)
			if r.IntN(60) == 0 {
				name = pick(r, structRareNames)
			}
			props.Set(name, genStructSchema(r, depth+1, false))
			names = append(names, name)
		}
		switch k := r.IntN(30); {
		case k == 0 && !top:
			s.Set("properties", []any{"x"})
		case k == 1 && !top:
		default:
			s.Set("properties", props)
		}
		switch k := r.IntN(40); {
		case k == 0:
			s.Set("required", "ab")
		case k == 1:
			s.Set("required", 5)
		case k == 2:
			s.Set("required", []any{[]any{"a"}})
		case k < 25:
			var req []any
			for _, nm := range names {
				if r.IntN(2) == 0 {
					req = append(req, nm)
				}
			}
			if r.IntN(5) == 0 {
				req = append(req, "missing")
			}
			s.Set("required", append([]any{}, req...))
		}
	case "array":
		if r.IntN(6) > 0 {
			s.Set("items", genStructSchema(r, depth+1, false))
		}
	}
	return s
}

func TestOracle(t *testing.T) {
	t.Run("StructuredResponse", testOracleStructuredResponse)
}

func testOracleStructuredResponse(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	var schemas []*pyjson.OrderedMap
	var srcs []string
	var calls []oracle.BatchCall
	for range oracletest.N() {
		s := genStructSchema(r, 0, true).(*pyjson.OrderedMap)
		text, err := pyjson.Dumps(s, pyjson.Options{})
		if err != nil {
			t.Fatal(err)
		}
		schemas = append(schemas, s)
		srcs = append(srcs, text)
		calls = append(calls, oracle.BatchCall{Fn: "jsonschema.structured_response",
			Args: map[string]any{"schema": json.RawMessage(text)}})
	}
	res, err := pool.CallMany(context.Background(), calls, 64)
	if err != nil {
		t.Fatal(err)
	}
	bad, errs := 0, 0
	for i, rr := range res {
		if rr.Err != nil {
			t.Fatalf("schema %s: oracle raised %s: %s", srcs[i], rr.Err.Class, rr.Err.Msg)
		}
		var want struct {
			texts
			Error *string `json:"error"`
		}
		if err := json.Unmarshal(rr.Raw, &want); err != nil {
			t.Fatal(err)
		}
		got, gerr := StructuredResponse(schemas[i])
		switch {
		case want.Error != nil:
			errs++
			if gerr == nil || gerr.Error() != addrRE.ReplaceAllString(*want.Error, "0x0") {
				t.Errorf("schema %s: python %q, go %v", srcs[i], *want.Error, gerr)
			} else {
				continue
			}
		case gerr != nil:
			t.Errorf("schema %s: go error %v", srcs[i], gerr)
		case got.FormatName() != want.Name:
			t.Errorf("schema %s: name %q, python %q", srcs[i], got.FormatName(), want.Name)
		case got.ProviderText() != want.Provider:
			t.Errorf("schema %s: provider differs\n%s", srcs[i], firstDiff(got.ProviderText(), want.Provider))
		case got.StrictText() != want.Strict:
			t.Errorf("schema %s: strict differs\n%s", srcs[i], firstDiff(got.StrictText(), want.Strict))
		default:
			continue
		}
		if bad++; bad > 10 {
			t.Fatal("too many mismatches")
		}
	}
	t.Logf("target jsonschema.structured_response: %d cases (%d Python errors), %d mismatches", len(res), errs, bad)
}

package entry

import (
	"errors"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
)

func TestThousands(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567", -10000: "-10,000"} {
		if got := thousands(n); got != want {
			t.Errorf("thousands(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestMergeProcessed(t *testing.T) {
	a, b := 2, 3
	if got := mergeProcessed(&a, &b); got == nil || *got != 5 {
		t.Fatalf("mergeProcessed(2, 3) = %v", got)
	}
	if mergeProcessed(&a, nil) != nil || mergeProcessed(nil, &b) != nil {
		t.Fatal("a nil side must make the sum nil")
	}
}

func TestNormalize(t *testing.T) {
	in, err := pyjson.LoadsString(`{"content": null, "entities": [{"text": "Ilse", "type": null}, {"text": "  "}, {"text": null}]}`)
	if err != nil {
		t.Fatal(err)
	}
	item := in.(*pyjson.OrderedMap)
	out, err := normalize([]pipeline.Item{item})
	if err != nil {
		t.Fatal(err)
	}
	got, err := pyjson.Dumps(out[0], pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"content": "", "entities": [{"text": "Ilse", "type": ""}]}`
	if got != want {
		t.Fatalf("normalize = %s, want %s", got, want)
	}
	if v, _ := item.Get("content"); v != nil {
		t.Fatal("normalize must not change the caller's item")
	}
}

func TestNormalizeMalformedEntities(t *testing.T) {
	for in, want := range map[string]string{
		`{"entities": ["x"]}`:                "AttributeError: 'str' object has no attribute 'get'",
		`{"entities": [null]}`:               "AttributeError: 'NoneType' object has no attribute 'get'",
		`{"entities": [{"text": "a"}, [1]]}`: "AttributeError: 'list' object has no attribute 'get'",
		`{"entities": [{"text": 5}]}`:        "AttributeError: 'int' object has no attribute 'strip'",
		`{"entities": {"text": "a"}}`:        "AttributeError: 'str' object has no attribute 'get'",
		`{"entities": "ab"}`:                 "AttributeError: 'str' object has no attribute 'get'",
		`{"entities": 3}`:                    "TypeError: 'int' object is not iterable",
		`{"entities": true}`:                 "TypeError: 'bool' object is not iterable",
	} {
		v, err := pyjson.LoadsString(in)
		if err != nil {
			t.Fatal(err)
		}
		_, err = normalize([]pipeline.Item{v.(*pyjson.OrderedMap)})
		var pe *pyval.Exception
		if !errors.As(err, &pe) || pe.Class+": "+pe.Msg != want {
			t.Errorf("normalize(%s) error = %v, want %s", in, err, want)
		}
	}
}

type cfgMap map[string]any

func (m cfgMap) Get(k string) any { return m[k] }

func TestAutoConsolidates(t *testing.T) {
	for _, c := range []struct {
		obs, auto any
		want      bool
	}{
		{true, true, true},
		{true, false, false},
		{false, true, false},
		{false, false, false},
		{nil, true, false},
	} {
		if got := autoConsolidates(cfgMap{"enable_observations": c.obs, "enable_auto_consolidation": c.auto}); got != c.want {
			t.Errorf("observations=%v auto=%v: got %v, want %v", c.obs, c.auto, got, c.want)
		}
	}
}

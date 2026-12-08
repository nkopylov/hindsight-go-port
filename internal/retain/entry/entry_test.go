package entry

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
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
	in, err := pyjson.LoadsString(`{"content": null, "entities": [{"text": "Ilse", "type": null}, {"text": "  "}, {"text": null}, "x"]}`)
	if err != nil {
		t.Fatal(err)
	}
	item := in.(*pyjson.OrderedMap)
	out := normalize([]pipeline.Item{item})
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

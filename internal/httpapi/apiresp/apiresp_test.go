package apiresp

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestFloatNotation(t *testing.T) {
	for _, c := range []struct {
		f    float64
		want string
	}{
		{1, "1.0"}, {1e16, "1e+16"}, {1e15, "1000000000000000.0"}, {123456789012345680000, "1.2345678901234568e+20"},
		{1.5e-7, "1.5e-7"}, {0.0001, "0.0001"}, {1e-5, "0.00001"}, {math.Copysign(0, -1), "-0.0"}, {5e-324, "5e-324"},
		{math.MaxFloat64, "1.7976931348623157e+308"}, {math.Inf(1), "null"}, {math.NaN(), "null"},
		{0.30000000000000004, "0.30000000000000004"}, {12345678.9, "12345678.9"}, {-2.5, "-2.5"},
	} {
		if got := string(appendFloat(nil, c.f)); got != c.want {
			t.Errorf("%v: got %s, want %s", c.f, got, c.want)
		}
	}
}

func TestPydanticTime(t *testing.T) {
	for _, c := range []struct {
		t    PydanticTime
		want string
	}{
		{PydanticTime{Time: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)}, `"2024-01-02T03:04:05Z"`},
		{PydanticTime{Time: time.Date(2024, 1, 2, 3, 4, 5, 120000000, time.UTC)}, `"2024-01-02T03:04:05.120000Z"`},
		{PydanticTime{Time: time.Date(2024, 1, 2, 3, 4, 5, 1000, time.FixedZone("", -12600))}, `"2024-01-02T03:04:05.000001-03:30"`},
		{PydanticTime{Time: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC), Naive: true}, `"2024-01-02T03:04:05"`},
		{PydanticTime{Time: time.Date(2024, 1, 2, 3, 4, 5, 0, time.FixedZone("", 3725))}, `"2024-01-02T03:04:05+01:02"`},
		{PydanticTime{Time: time.Date(2024, 1, 2, 3, 4, 5, 0, time.FixedZone("", -30))}, `"2024-01-02T03:04:05-00:00"`},
		{PydanticTime{Time: time.Date(5, 1, 2, 3, 4, 5, 0, time.UTC)}, `"0005-01-02T03:04:05Z"`},
	} {
		b, _ := c.t.AppendJSON(nil)
		if string(b) != c.want {
			t.Errorf("got %s, want %s", b, c.want)
		}
		var back PydanticTime
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if again, _ := back.AppendJSON(nil); string(again) != c.want {
			t.Errorf("round trip of %s gave %s", c.want, again)
		}
	}
}

func TestStringEscapes(t *testing.T) {
	got, err := appendString(nil, "a\"\\\b\f\n\r\t\x00\x1f\x7f <>&é😀")
	if err != nil {
		t.Fatal(err)
	}
	if want := `"a\"\\\b\f\n\r\t\u0000\u001f` + "\x7f <>&é😀\""; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if _, err := appendString(nil, "\xed\xa0\x80"); err == nil {
		t.Error("a lone surrogate encoded")
	}
}

func TestZeroValues(t *testing.T) {
	b, err := Marshal(DocumentEvent{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"document_id":"","kind":"","created_at":"0001-01-01T00:00:00Z","operation_id":null,"fact_id":null,` +
		`"facts_added":0,"facts_removed":0,"observations_created":{"count":0,"ids":[]},` +
		`"observations_updated":{"count":0,"ids":[]},"observations_removed":{"count":0,"ids":[]}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestOpenRowExtras(t *testing.T) {
	in := `{"id":"1","label":"l","text":"t","date":"d","context":"c","entities":"None","color":"#fff","Text":[1.0,null],"z":{"b":1,"a":2}}`
	var v MemoryGraphNodeData
	if err := json.Unmarshal([]byte(in), &v); err != nil {
		t.Fatal(err)
	}
	if v.Text != "t" || v.Extra.Len() != 2 {
		t.Fatalf("decoded %+v", v)
	}
	if b, _ := Marshal(v); string(b) != in {
		t.Errorf("got %s", b)
	}
	if err := json.Unmarshal([]byte(`{"tag":"a","count":1,"x":2}`), new(TagItem)); err == nil {
		t.Error("a closed model took an unknown key")
	}
}

func TestAddDeprecatedPageTriggerKey(t *testing.T) {
	var r BankConfigResponse
	if err := json.Unmarshal([]byte(`{"bank_id":"b","config":{"knowledge_page_default_trigger":0,"page_default_trigger":"x"},"overrides":{"a":1}}`), &r); err != nil {
		t.Fatal(err)
	}
	cached := r.Config
	r.AddDeprecatedPageTriggerKey()
	b, _ := Marshal(r)
	if want := `{"bank_id":"b","config":{"knowledge_page_default_trigger":"x","page_default_trigger":"x"},"overrides":{"a":1}}`; string(b) != want {
		t.Errorf("got %s", b)
	}
	if v, _ := cached.Get("knowledge_page_default_trigger"); v.V != int64(0) {
		t.Errorf("the original config changed: %v", v.V)
	}
}

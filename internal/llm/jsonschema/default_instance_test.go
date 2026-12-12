package jsonschema

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestStructuredResponseDefaultInstance(t *testing.T) {
	for _, tc := range []struct{ schema, want string }{
		{`{"properties": {"a": {}}}`, `{"a": null}`},
		{`{"properties": {"b": {"type": "string"}, "a": {"type": "integer"}}}`, `{"b": null, "a": null}`},
		{`{"properties": {"a": {"type": "string"}}, "required": ["a"]}`, `null`},
	} {
		v, err := pyjson.LoadsString(tc.schema)
		if err != nil {
			t.Fatal(err)
		}
		s, err := StructuredResponse(v.(*pyjson.OrderedMap))
		if err != nil {
			t.Fatalf("%s: %v", tc.schema, err)
		}
		var got any
		if d := s.DefaultInstance(); d != nil {
			got = d
		}
		text, err := pyjson.Dumps(got, pyjson.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if text != tc.want {
			t.Errorf("%s: DefaultInstance = %s, want %s", tc.schema, text, tc.want)
		}
	}
}

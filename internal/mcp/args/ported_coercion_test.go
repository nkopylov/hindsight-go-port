package args

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func loadsMap(t *testing.T, s string) *pyjson.OrderedMap {
	t.Helper()
	v, err := pyjson.LoadsString(s)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*pyjson.OrderedMap)
}

func TestCollectCoercibleTypes(t *testing.T) {
	for _, c := range []struct {
		name, schema  string
		array, object bool
	}{
		{"direct_array_type", `{"type": "array", "items": {"type": "string"}}`, true, false},
		{"anyof_nullable_array", `{"anyOf": [{"type": "array", "items": {"type": "string"}}, {"type": "null"}]}`, true, false},
		{"oneof_nullable_array", `{"oneOf": [{"type": "array", "items": {"type": "string"}}, {"type": "null"}]}`, true, false},
		{"direct_object_type", `{"type": "object"}`, false, true},
		{"anyof_nullable_object", `{"anyOf": [{"type": "object"}, {"type": "null"}]}`, false, true},
		{"oneof_nullable_object", `{"oneOf": [{"type": "object"}, {"type": "null"}]}`, false, true},
		{"string_type_ignored", `{"type": "string"}`, false, false},
		{"integer_type_ignored", `{"type": "integer"}`, false, false},
		{"number_type_ignored", `{"type": "number"}`, false, false},
		{"boolean_type_ignored", `{"type": "boolean"}`, false, false},
		{"null_type_ignored", `{"type": "null"}`, false, false},
		{"anyof_string_or_null_ignored", `{"anyOf": [{"type": "string"}, {"type": "null"}]}`, false, false},
		{"anyof_integer_or_null_ignored", `{"anyOf": [{"type": "integer"}, {"type": "null"}]}`, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, o := coercible(loadsMap(t, c.schema))
			if a != c.array || o != c.object {
				t.Fatalf("got array=%v object=%v", a, o)
			}
		})
	}
}

// coerceArgs applies the string coercion to every named parameter, like _coerce_string_json.
func coerceArgs(t *testing.T, args *pyjson.OrderedMap, arrays, objects []string) *pyjson.OrderedMap {
	t.Helper()
	out := pyjson.NewOrderedMap()
	for k, v := range args.All() {
		p := param{name: k}
		for _, a := range arrays {
			p.array = p.array || a == k
		}
		for _, o := range objects {
			p.object = p.object || o == k
		}
		c, err := coerceString(p, v)
		if err != nil {
			t.Fatal(err)
		}
		out.Set(k, c)
	}
	return out
}

func TestCoerceStringJSON(t *testing.T) {
	for _, c := range []struct {
		name, args, want string
		arrays, objects  []string
	}{
		{"coerce_string_to_list", `{"tags": "[\"tag1\", \"tag2\"]", "query": "hello"}`, `{"tags": ["tag1", "tag2"], "query": "hello"}`, []string{"tags"}, nil},
		{"coerce_empty_list_string", `{"tags": "[]"}`, `{"tags": []}`, []string{"tags"}, nil},
		{"native_list_passthrough", `{"tags": ["a", "b"]}`, `{"tags": ["a", "b"]}`, []string{"tags"}, nil},
		{"coerce_string_to_dict", `{"metadata": "{\"key\": \"value\"}"}`, `{"metadata": {"key": "value"}}`, nil, []string{"metadata"}},
		{"coerce_empty_dict_string", `{"metadata": "{}"}`, `{"metadata": {}}`, nil, []string{"metadata"}},
		{"native_dict_passthrough", `{"metadata": {"key": "value"}}`, `{"metadata": {"key": "value"}}`, nil, []string{"metadata"}},
		{"none_passthrough", `{"tags": null}`, `{"tags": null}`, []string{"tags"}, nil},
		{"invalid_json_string_passthrough", `{"tags": "not-json"}`, `{"tags": "not-json"}`, []string{"tags"}, nil},
		{"wrong_json_type_not_coerced_list", `{"tags": "{\"key\": \"value\"}"}`, `{"tags": "{\"key\": \"value\"}"}`, []string{"tags"}, nil},
		{"wrong_json_type_not_coerced_dict", `{"metadata": "[\"a\", \"b\"]"}`, `{"metadata": "[\"a\", \"b\"]"}`, nil, []string{"metadata"}},
		{"string_param_not_touched", `{"query": "[\"looks\", \"like\", \"json\"]"}`, `{"query": "[\"looks\", \"like\", \"json\"]"}`, nil, nil},
		{"integer_param_not_touched", `{"max_tokens": 4096}`, `{"max_tokens": 4096}`, nil, nil},
		{"boolean_param_not_touched", `{"verbose": true}`, `{"verbose": true}`, nil, nil},
		{"missing_param_no_error", `{"query": "hello"}`, `{"query": "hello"}`, []string{"tags"}, []string{"metadata"}},
		{"multiple_params_coerced",
			`{"tags": "[\"a\", \"b\"]", "types": "[\"world\"]", "metadata": "{\"source\": \"test\"}", "query": "hello", "max_tokens": 4096}`,
			`{"tags": ["a", "b"], "types": ["world"], "metadata": {"source": "test"}, "query": "hello", "max_tokens": 4096}`,
			[]string{"tags", "types"}, []string{"metadata"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := dumps(coerceArgs(t, loadsMap(t, c.args), c.arrays, c.objects))
			if want := dumps(loadsMap(t, c.want)); got != want {
				t.Fatalf("got  %s\nwant %s", got, want)
			}
		})
	}
}

// testTool is the integration tests' tool: query: str, max_tokens: int = 100, verbose: bool = False,
// tags: list[str] | None = None, metadata: dict[str, str] | None = None; its schema is FastMCP's.
type testTool struct {
	Query     string             `json:"query"`
	MaxTokens int                `json:"max_tokens"`
	Verbose   bool               `json:"verbose"`
	Tags      []string           `json:"tags"`
	Metadata  *pyjson.OrderedMap `json:"metadata"`
}

const testToolSchema = `{"additionalProperties": false, "properties": {"query": {"type": "string"},
 "max_tokens": {"default": 100, "type": "integer"}, "verbose": {"default": false, "type": "boolean"},
 "tags": {"anyOf": [{"items": {"type": "string"}, "type": "array"}, {"type": "null"}], "default": null},
 "metadata": {"anyOf": [{"additionalProperties": {"type": "string"}, "type": "object"}, {"type": "null"}], "default": null}},
 "required": ["query"], "type": "object"}`

func runTestTool(t *testing.T, args string) *testTool {
	t.Helper()
	d := newDecoder("test_tool", json.RawMessage(testToolSchema), reflect.TypeFor[testTool]())
	v, err := d.decode(json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	return v.Interface().(*testTool)
}

func TestMakeToolsTolerantIntegration(t *testing.T) {
	t.Run("coerces_string_encoded_list", func(t *testing.T) {
		if got := runTestTool(t, `{"query": "hi", "tags": "[\"a\", \"b\"]"}`); !reflect.DeepEqual(got.Tags, []string{"a", "b"}) {
			t.Fatal(got.Tags)
		}
	})
	t.Run("coerces_string_encoded_dict", func(t *testing.T) {
		if got := runTestTool(t, `{"query": "hi", "metadata": "{\"k\": \"v\"}"}`); dumps(got.Metadata) != `{"k": "v"}` {
			t.Fatal(dumps(got.Metadata))
		}
	})
	t.Run("native_types_pass_through", func(t *testing.T) {
		got := runTestTool(t, `{"query": "hi", "max_tokens": 200, "verbose": true, "tags": ["x"], "metadata": {"a": "b"}}`)
		if got.Query != "hi" || got.MaxTokens != 200 || !got.Verbose || !reflect.DeepEqual(got.Tags, []string{"x"}) || dumps(got.Metadata) != `{"a": "b"}` {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("strips_extra_args_and_coerces", func(t *testing.T) {
		if got := runTestTool(t, `{"query": "hi", "tags": "[\"x\"]", "explanation": "LLM added this"}`); !reflect.DeepEqual(got.Tags, []string{"x"}) {
			t.Fatal(got.Tags)
		}
	})
	t.Run("string_param_not_coerced", func(t *testing.T) {
		if got := runTestTool(t, `{"query": "[\"this\", \"is\", \"a\", \"string\"]"}`); got.Query != `["this", "is", "a", "string"]` {
			t.Fatal(got.Query)
		}
	})
	t.Run("integer_param_not_coerced", func(t *testing.T) {
		if got := runTestTool(t, `{"query": "hi", "max_tokens": 50}`); got.MaxTokens != 50 {
			t.Fatal(got.MaxTokens)
		}
	})
	t.Run("boolean_param_not_coerced", func(t *testing.T) {
		if got := runTestTool(t, `{"query": "hi", "verbose": true}`); !got.Verbose {
			t.Fatal(got.Verbose)
		}
	})
}

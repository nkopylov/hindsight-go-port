package pyjson

import (
	"errors"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func om(kv ...any) *OrderedMap {
	m := NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func TestDumpsGolden(t *testing.T) {
	text := "\u00e9\u2028\x7f\x1f\U0001f600<&>"
	tree := om("a", []any{1, om("b", []any{}), om()}, "c", text)
	big1, _ := new(big.Int).SetString("12345678901234567890", 10)
	tenth := 0.1
	zone := time.FixedZone("", 5*3600+30*60+15)
	cases := []struct {
		name string
		v    any
		o    Options
		want string
	}{
		{"indent2", tree, Options{Indent: Spaces(2), EnsureASCII: true},
			"{\n  \"a\": [\n    1,\n    {\n      \"b\": []\n    },\n    {}\n  ],\n  \"c\": \"\\u00e9\\u2028\\u007f\\u001f\\ud83d\\ude00<&>\"\n}"},
		{"indent0 raw", tree, Options{Indent: Spaces(0)},
			"{\n\"a\": [\n1,\n{\n\"b\": []\n},\n{}\n],\n\"c\": \"\u00e9\u2028\x7f\\u001f\U0001f600<&>\"\n}"},
		{"indent with default seps", []any{1, []any{2}}, Options{Indent: Spaces(2), Separators: &[2]string{", ", ": "}},
			"[\n  1, \n  [\n    2\n  ]\n]"},
		{"floats", []any{math.NaN(), math.Inf(1), math.Inf(-1), 1e16, 1e15, 1e-5, tenth + 0.2, 5e-324, math.MaxFloat64, big1},
			Options{EnsureASCII: true},
			"[NaN, Infinity, -Infinity, 1e+16, 1000000000000000.0, 1e-05, 0.30000000000000004, 5e-324, 1.7976931348623157e+308, 12345678901234567890]"},
		{"default str", om("t", time.Date(2024, 1, 15, 10, 30, 0, 1500000, zone), "u", uuid.UUID{15: 10},
			"z", time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC)), Options{EnsureASCII: true, DefaultStr: true},
			`{"t": "2024-01-15 10:30:00.001500+05:30:15", "u": "00000000-0000-0000-0000-00000000000a", "z": "2024-01-15 00:00:00+00:00"}`},
		{"sort keys", om("b", 1, "a", 2, "é", 3, "Z", 4), Options{EnsureASCII: true, SortKeys: true},
			`{"Z": 4, "a": 2, "b": 1, "\u00e9": 3}`},
		{"sorted go map", map[string]int{"b": 1, "a": 2}, Options{SortKeys: true, Separators: &[2]string{",", ":"}},
			`{"a":2,"b":1}`},
		{"scalars", []any{nil, true, false, math.Copysign(0, -1), float32(0.1), int8(-3), uint64(math.MaxUint64), "x"}, Options{},
			`[null, true, false, -0.0, 0.10000000149011612, -3, 18446744073709551615, "x"]`},
	}
	for _, c := range cases {
		got, err := Dumps(c.v, c.o)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestDumpsErrors(t *testing.T) {
	var pe *Error
	_, err := Dumps(om("t", time.Unix(0, 0)), Options{})
	if !errors.As(err, &pe) || pe.Class != "TypeError" || pe.Msg != "Object of type datetime is not JSON serializable" {
		t.Errorf("datetime without default: %v", err)
	}
	if _, err := Dumps(map[string]int{"a": 1}, Options{}); !errors.As(err, &pe) || pe.Class != "TypeError" {
		t.Errorf("unordered map: %v", err)
	}
	if _, err := Dumps("\xff", Options{}); !errors.As(err, &pe) || pe.Class != "ValueError" {
		t.Errorf("invalid UTF-8: %v", err)
	}
}

func TestOrderedMapKeepsFirstPosition(t *testing.T) {
	m := om("a", 1, "b", 2, "a", 3)
	if got := strings.Join(m.Keys(), ","); got != "a,b" {
		t.Fatalf("keys %s", got)
	}
	if v, _ := m.Get("a"); v != 3 {
		t.Fatalf("a = %v", v)
	}
}

func TestLoadsGolden(t *testing.T) {
	cases := []struct{ in, ascii, raw string }{
		{`{"a":1,"b":2,"a":3}`, `{"a": 3, "b": 2}`, `{"a": 3, "b": 2}`},
		{`[1.5, -0, 1E400, -1e400, 1e-400, NaN, -Infinity, 12345678901234567890123]`,
			`[1.5, 0, Infinity, -Infinity, 0.0, NaN, -Infinity, 12345678901234567890123]`, ""},
		{`"\ud800\udc00\ud800 \udc00"`, `"\ud800\udc00\ud800 \udc00"`, "\"\U00010000\xed\xa0\x80 \xed\xb0\x80\""},
		{"\"\xed\xa0\x80\xed\xb0\x80\"", `"\ud800\udc00"`, "\"\xed\xa0\x80\xed\xb0\x80\""},
		{" \t\n\r[] ", `[]`, ""},
	}
	for _, c := range cases {
		v, err := Loads([]byte(c.in))
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if got, _ := Dumps(v, Options{EnsureASCII: true}); got != c.ascii {
			t.Errorf("%q ascii: got %q want %q", c.in, got, c.ascii)
		}
		if c.raw == "" {
			continue
		}
		if got, _ := Dumps(v, Options{}); got != c.raw {
			t.Errorf("%q raw: got %q want %q", c.in, got, c.raw)
		}
	}
}

func TestLoadsErrors(t *testing.T) {
	cases := []struct{ in, want string }{
		{"[1,]", "Expecting value: line 1 column 4 (char 3)"},
		{`{"a":1,}`, "Expecting property name enclosed in double quotes: line 1 column 8 (char 7)"},
		{`"\u12`, `Invalid \uXXXX escape: line 1 column 3 (char 2)`},
		{`"\u1234`, `Invalid \uXXXX escape: line 1 column 3 (char 2)`},
		{`"\ud800\u12"`, `Invalid \uXXXX escape: line 1 column 9 (char 8)`},
		{"1e", "Extra data: line 1 column 2 (char 1)"},
		{"-", "Expecting value: line 1 column 1 (char 0)"},
		{"[01]", "Expecting ',' delimiter: line 1 column 3 (char 2)"},
		{"-Inf", "Expecting value: line 1 column 1 (char 0)"},
		{"\"a\x01\"", "Invalid control character at: line 1 column 3 (char 2)"},
		{`{"a" 1}`, "Expecting ':' delimiter: line 1 column 6 (char 5)"},
		{"  ", "Expecting value: line 1 column 3 (char 2)"},
		{`"\x"`, `Invalid \escape: line 1 column 2 (char 1)`},
		{`"abc\`, "Unterminated string starting at: line 1 column 1 (char 0)"},
		{"[\n\"é\",\n x]", "Expecting value: line 3 column 2 (char 8)"},
	}
	for _, c := range cases {
		_, err := Loads([]byte(c.in))
		var de *DecodeError
		if !errors.As(err, &de) || de.Error() != c.want {
			t.Errorf("%q: got %v, want %s", c.in, err, c.want)
		}
	}
	var de *DecodeError
	if _, err := LoadsString("\ufeff1"); !errors.As(err, &de) || de.Msg != "Unexpected UTF-8 BOM (decode using utf-8-sig)" || de.Pos != 0 {
		t.Errorf("BOM str: %v", err)
	}
	var pe *Error
	if _, err := Loads([]byte("-" + strings.Repeat("1", 4301))); !errors.As(err, &pe) || pe.Class != "ValueError" ||
		pe.Msg != "Exceeds the limit (4300 digits) for integer string conversion: value has 4301 digits; use sys.set_int_max_str_digits() to increase the limit" {
		t.Errorf("long int: %v", err)
	}
	if _, err := Loads([]byte("\"\xed\xa0\"")); !errors.As(err, &pe) || pe.Class != "UnicodeDecodeError" {
		t.Errorf("bad utf-8: %v", err)
	}
}

func TestLoadsEncodings(t *testing.T) {
	cases := []struct{ in, ascii string }{
		{"\xff\xfe1\x00", "1"},
		{"\xfe\xff\x001", "1"},
		{"1\x00", "1"},
		{"\"\x00\x00\xd8\"\x00", `"\ud800"`},
		{"\xef\xbb\xbf1", "1"},
		{"\x00\x00\x001", "1"},
		{"1\x00\x00\x00", "1"},
		{"\"\x00\x00\x00\x00\xd8\x00\x00\"\x00\x00\x00", `"\ud800"`},
	}
	for _, c := range cases {
		v, err := Loads([]byte(c.in))
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if got, _ := Dumps(v, Options{EnsureASCII: true}); got != c.ascii {
			t.Errorf("%q: got %s want %s", c.in, got, c.ascii)
		}
	}
	var pe *Error
	if _, err := Loads([]byte("\"\x00\x00\x00\x00\x00\x11\x00\"\x00\x00\x00")); !errors.As(err, &pe) || pe.Class != "UnicodeDecodeError" {
		t.Errorf("utf-32 out of range: %v", err)
	}
}

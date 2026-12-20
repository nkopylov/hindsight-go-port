package pyjson

import (
	"strings"
	"testing"
)

// The messages are pydantic 2 / jiter's (TypeAdapter(Any).validate_json in the 1.3.3 venv).
func TestJiterError(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"semantic": 0.5}`, ""},
		{` 3 `, ""},
		{`NaN`, ""},
		{`-Infinity`, ""},
		{`1e400`, ""},
		{`abc`, "expected value at line 1 column 1"},
		{`Привет`, "expected value at line 1 column 1"},
		{`5.`, "EOF while parsing a value at line 1 column 2"},
		{`1_000`, "trailing characters at line 1 column 2"},
		{`+4`, "expected value at line 1 column 1"},
		{`00`, "invalid number at line 1 column 2"},
		{`--1`, "invalid number at line 1 column 2"},
		{`1.e3`, "invalid number at line 1 column 3"},
		{`tru`, "EOF while parsing a value at line 1 column 3"},
		{`nan`, "expected ident at line 1 column 2"},
		{`{`, "EOF while parsing an object at line 1 column 1"},
		{`[1 2]`, "expected `,` or `]` at line 1 column 4"},
		{`{"a" 1}`, "expected `:` at line 1 column 6"},
		{`{1:2}`, "key must be a string at line 1 column 2"},
		{`[1,]`, "trailing comma at line 1 column 4"},
		{`{"a":1,}`, "trailing comma at line 1 column 8"},
		{`"a\x"`, "invalid escape at line 1 column 4"},
		{`"\u12"`, "EOF while parsing a string at line 1 column 6"},
		{`"\ud800"`, "unexpected end of hex escape at line 1 column 8"},
		{`"\ud83d\de00"`, "unexpected end of hex escape at line 1 column 9"},
		{`"\uDC00"`, "lone leading surrogate in hex escape at line 1 column 7"},
		{"\"\x01\"", `control character (\u0000-\u001F) found while parsing a string at line 1 column 2`},
		{"\n\nab", "expected value at line 3 column 1"},
		{"{\n\"a\": x}", "expected value at line 2 column 6"},
		{`  `, "EOF while parsing a value at line 1 column 2"},
		{strings.Repeat("[", 201) + strings.Repeat("]", 201), ""},
		{strings.Repeat("[", 201) + "1" + strings.Repeat("]", 201), "recursion limit exceeded at line 1 column 202"},
		{strings.Repeat(`{"a":`, 201) + "1" + strings.Repeat("}", 201), "recursion limit exceeded at line 1 column 1006"},
	} {
		if got := JiterError(c.in); got != c.want {
			t.Errorf("JiterError(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

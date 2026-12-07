package jsonparse

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const goldenPath = "../../../testdata/jsonparse/golden.jsonl"

// outcome renders a result as the oracle does: json.dumps(v, ensure_ascii=True), or the exception.
func outcome(v any, err error) string {
	if err != nil {
		var de *pyjson.DecodeError
		var pe *pyjson.Error
		var ex *pyval.Exception
		switch {
		case errors.As(err, &de):
			return "error JSONDecodeError: " + de.Error()
		case errors.As(err, &pe):
			return "error " + pe.Class + ": " + pe.Msg
		case errors.As(err, &ex):
			return "error " + ex.Class + ": " + ex.Msg
		}
		return "error ?: " + err.Error()
	}
	s, derr := pyjson.Dumps(v, pyjson.Options{EnsureASCII: true})
	if derr != nil {
		return "dumps failed: " + derr.Error()
	}
	return s
}

var seedCases = []string{
	`{"a": 1}`,
	"```json\n{\"facts\": [{\"what\": \"x\"}]}\n```",
	"{\"a\": \"line\nbreak\"}",
	"{\"a\": \"x\x01y\", \"b\": [1, 2,]}",
	"{'a': 'single', b: tru}",
	`{"facts": [{"what": "unterminated`,
	"",
	"not json at all",
	`{"a": 1e999, "b": 01, "c": 1_000}`,
	"{\"a\": \"\xed\xa0\xbd\"",
	`{"a": "x"} {"a": "y"}`,
	`[1, 2] , [3]`,
	`(1, 2)`,
	`(0)`,
	`{"key": "value", "key": "dup"}`,
	`[{"a": 1, "a": 2}]`,
	`{"a": [1, 2], [3, 4]}`,
	`{"rows": [[1, 2], 3, 4], [5, 6]}`,
	`{\"a\": 1}`,
	`{"a" "b"}`,
	`{"a": "he said "hi" to me", "b": 2}`,
	`["a "quoted" word", "b"]`,
	`{"re": "[^"]+", "x": 1}`,
	`{"a": „low quote” end}`,
	`{"a": “smart”}`,
	`{"a": "x\\", "b": "y"}`,
	`{"a": "é\x41\q"}`,
	`{"code": "a } b", "x": {"y": 1}}`,
	"{\"a\": \"see ```json {\\\"b\\\": 1}``` here\"}",
	`{"a": 1,, 2, "b": 3}`,
	`{"n": 1e, "m": 2.5e+, "o": 1/2, "p": 1,000}`,
	`{a: True, b: None, c: FALSE}`,
	`/* c */ {"a": 1} // tail`,
	`# comment` + "\n" + `{"a": [1, # x` + "\n" + `2]}`,
	`"k": 1}`,
	`  "k": "v", "j": 2}`,
	`{"a": [1, 2, "b": 3}`,
	`{"a": {"b": 1}, "c"`,
	`[1, 2, ...]`,
	`{"list": [1, 2], "x": , "y": }`,
	`{"a": "multi` + "\n" + `line` + "\n",
	`{"a": "1234567890123456789012345678901234567890"}`,
	`[` + "\"\xed\xb0\x80\"" + `]`,
	"{\"```json [1]``` x: 1}",
	"{\"k\": \"```json false``` rest\"}",
	`{"a": 1` + strings.Repeat("1", 4300) + `} x`,
	`{"a": 1` + strings.Repeat("1", 4300) + `, "b": tru`,
	`{"a": [1, 2` + strings.Repeat("3", 4400) + `, x`,
	strings.Repeat("[", 100) + "1" + strings.Repeat("]", 99),
	strings.Repeat(`{"a": `, 60) + "1",
}

func TestSeedsDoNotPanic(t *testing.T) {
	for _, raw := range seedCases {
		_, _ = Parse(raw)
		_, _ = Repair(raw)
	}
}

type goldenCase struct {
	Raw    string `json:"raw,omitempty"`
	RawHex string `json:"raw_hex,omitempty"`
	Parse  string `json:"parse"`
	Repair string `json:"repair"`
}

func (c goldenCase) input() (string, error) {
	if c.RawHex == "" {
		return c.Raw, nil
	}
	b, err := hex.DecodeString(c.RawHex)
	return string(b), err
}

// TestGolden replays the oracle answers committed in testdata/jsonparse (regenerate with
// go test -tags oracle -run TestOracleGolden -update ./internal/llm/jsonparse/).
func TestGolden(t *testing.T) {
	f, err := os.Open(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	n := 0
	for sc.Scan() {
		var c goldenCase
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		raw, err := c.input()
		if err != nil {
			t.Fatal(err)
		}
		if got := outcome(Parse(raw)); got != c.Parse {
			t.Errorf("Parse(%q)\n got  %s\n want %s", raw, got, c.Parse)
		}
		if got := outcome(Repair(raw)); got != c.Repair {
			t.Errorf("Repair(%q)\n got  %s\n want %s", raw, got, c.Repair)
		}
		n++
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("empty golden file")
	}
}

func TestEscapeControlChars(t *testing.T) {
	for in, want := range map[string]string{
		"{\"a\": \"x\ny\"}":  `{"a": "x\ny"}`,
		"{\n\"a\":\t1}":      `{ "a": 1}`,
		"\"\\\"\n\"":         `"\"\n"`,
		"\"\x01\x7f\b\f\r\"": `"  \b\f\r"`,
	} {
		if got := escapeControlChars(in); got != want {
			t.Errorf("escapeControlChars(%q) = %q, want %q", in, got, want)
		}
	}
}

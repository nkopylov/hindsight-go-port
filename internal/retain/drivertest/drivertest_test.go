package drivertest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

func TestLoadValidates(t *testing.T) {
	bad := map[string]string{
		"dup":       `{"name":"x","steps":[{"name":"a","op":"ensure_bank"},{"name":"a","op":"ensure_bank"}]}`,
		"reserved":  `{"name":"x","steps":[{"name":"final","op":"ensure_bank"}]}`,
		"noop":      `{"name":"x","steps":[{"name":"a"}]}`,
		"txcalls":   `{"name":"x","steps":[{"name":"a","op":"tx"}]}`,
		"txnamed":   `{"name":"x","steps":[{"name":"a","op":"tx","calls":[{"op":"ensure_bank"}]}]}`,
		"expect":    `{"name":"x","steps":[{"name":"a","op":"ensure_bank","expect":"maybe"}]}`,
		"unknown":   `{"name":"x","steps":[{"name":"a","op":"ensure_bank","bogus":1}]}`,
		"capture":   `{"name":"x","steps":[{"name":"a","op":"sql","capture":{"v":""}}]}`,
		"emptyname": `{"name":"","steps":[{"name":"a","op":"ensure_bank"}]}`,
	}
	dir := t.TempDir()
	for name, body := range bad {
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil {
			t.Errorf("%s: loaded, want an error", name)
		}
	}
}

func TestSelftestFilesLoad(t *testing.T) {
	files, err := filepath.Glob("../../../testdata/drive/*/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no steps files under testdata/drive")
	}
	for _, f := range files {
		if _, err := Load(f); err != nil {
			t.Error(err)
		}
	}
}

func TestSubstituteAndExtract(t *testing.T) {
	vars := map[string]any{"ids": []any{"u1", "u2"}}
	got, err := Substitute(map[string]any{"a": []any{map[string]any{"$var": "ids"}, 1}, "b": map[string]any{"$uuid": "x"}}, vars)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if string(b) != `{"a":[["u1","u2"],1],"b":{"$uuid":"x"}}` {
		t.Errorf("substitute: %s", b)
	}
	if _, err := Substitute(map[string]any{"$var": "missing"}, vars); err == nil {
		t.Error("missing variable substituted")
	}
	res := map[string]any{"memory_ids": []any{[]any{"m1"}}}
	if v, err := Extract(res, "memory_ids.0.0"); err != nil || v != "m1" {
		t.Errorf("extract: %v %v", v, err)
	}
	if _, err := Extract(res, "memory_ids.3"); err == nil {
		t.Error("out-of-range index extracted")
	}
}

func TestDecodeTags(t *testing.T) {
	v, err := Decode(map[string]any{
		"t":   map[string]any{"$dt": "2024-03-01T10:00:00+01:00"},
		"u":   map[string]any{"$uuid": "0b0e"},
		"tp":  map[string]any{"$tuple": []any{"a", "b"}},
		"obj": map[string]any{"$type": "retain.types.RetainContent", "fields": map[string]any{"content": "x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	if tm, ok := m["t"].(time.Time); !ok || !tm.Equal(time.Date(2024, 3, 1, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("$dt: %v", m["t"])
	}
	if m["u"] != "0b0e" {
		t.Errorf("$uuid: %v", m["u"])
	}
	if tp, ok := m["tp"].([]any); !ok || len(tp) != 2 {
		t.Errorf("$tuple: %v", m["tp"])
	}
	if ty, ok := m["obj"].(Typed); !ok || ty.Type != "retain.types.RetainContent" || ty.Fields["content"] != "x" {
		t.Errorf("$type: %#v", m["obj"])
	}
}

// An op without a Go implementation answers not_implemented, it is never skipped or reported ok.
func TestLoopMarksNotImplemented(t *testing.T) {
	e := &Env{Clock: clock.NewFixed(time.Date(2024, 1, 2, 3, 4, 5, 600000000, time.UTC))}
	in := strings.Join([]string{
		`{"step":"a","op":"memories.pg.retain.no_such_function","args":{}}`,
		`{"step":"b","op":"clock_now"}`,
		`{"step":"c","op":"tx","calls":[{"op":"clock_now"},{"op":"memories.pg.retain.no_such_function"}]}`,
		`not json`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := Loop(context.Background(), e, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var got []Response
	dec := json.NewDecoder(&out)
	for dec.More() {
		var r Response
		if err := dec.Decode(&r); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	want := []string{StatusNotImplemented, StatusOK, StatusNotImplemented, StatusError}
	if len(got) != len(want) {
		t.Fatalf("%d responses, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Status != w {
			t.Errorf("response %d: %+v, want status %s", i, got[i], w)
		}
	}
	if string(got[1].Result) != `"2024-01-02T03:04:05.600000+00:00"` {
		t.Errorf("clock_now: %s", got[1].Result)
	}
}

type pyErr struct{}

func (pyErr) Error() string   { return "conflict" }
func (pyErr) PyClass() string { return "ConcurrentAppendConflict" }

func TestErrorClass(t *testing.T) {
	if c := ErrorClass(errors.Join(errors.New("x"), pyErr{})); c != "ConcurrentAppendConflict" {
		t.Errorf("class %s", c)
	}
	if c := ErrorClass(errors.New("x")); !strings.HasPrefix(c, "go:") {
		t.Errorf("class %s", c)
	}
}

package transfer

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func zipOf(t *testing.T, entries ...string) *archive {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if entries[0] != "manifest.json" {
		entries = append(entries, "manifest.json", "{}")
	}
	for i := 0; i < len(entries); i += 2 {
		f, err := w.Create(entries[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(entries[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	a, err := openArchive(bytes.NewReader(b.Bytes()), int64(b.Len()), documentEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// The texts are pydantic 2.14's for the models of Hindsight 1.4.0.
func TestManifestErrors(t *testing.T) {
	const link = "\n    For further information visit https://errors.pydantic.dev/2.14/v/"
	for in, want := range map[string]string{
		"{bad": "1 validation error for TransferManifest\n  Invalid JSON: key must be a string at line 1 column 2 [type=json_invalid, input_value=b'{bad', input_type=bytes]" + link + "json_invalid",
		"":     "1 validation error for TransferManifest\n  Invalid JSON: EOF while parsing a value at line 1 column 0 [type=json_invalid, input_value=b'', input_type=bytes]" + link + "json_invalid",
		"[]":   "1 validation error for TransferManifest\n  Input should be an object [type=model_type, input_value=[], input_type=list]" + link + "model_type",
	} {
		_, err := zipOf(t, "manifest.json", in).manifest()
		if err == nil || err.Error() != want {
			t.Errorf("%q:\n got %v\nwant %s", in, err, want)
		}
	}
}

func TestRowsAcrossReads(t *testing.T) {
	var want []string
	var b strings.Builder
	for i := range 40 {
		row := fmt.Sprintf(`{"n": %d, "t": "%s]},{\"é"}`, i, strings.Repeat("x", i*4000))
		want = append(want, row)
		b.WriteString([]string{"[", " , "}[min(i, 1)] + row)
	}
	b.WriteString(" ]\n")
	i := 0
	for r, err := range zipOf(t, "rows.json", b.String()).rows("rows.json") {
		if err != nil {
			t.Fatal(err)
		}
		if got, err := pyjson.Dumps(r, pyjson.Options{}); err != nil || got != want[i] {
			t.Fatalf("row %d: %.80s %v", i, got, err)
		}
		i++
	}
	if i != len(want) {
		t.Fatalf("%d rows, want %d", i, len(want))
	}
}

func TestRowsOfBrokenArrays(t *testing.T) {
	for _, in := range []string{`{}`, `[{"a": 1}`, `[{"a": 1}, {`, `[{"a": 1}, x]`, ``} {
		var err error
		for _, e := range zipOf(t, "rows.json", in).rows("rows.json") {
			err = e
		}
		if err == nil {
			t.Errorf("%q was read without an error", in)
		}
	}
	for r, err := range zipOf(t, "other.json", "[]").rows("rows.json") {
		t.Errorf("an entry that is not there gives %v, %v", r, err)
	}
}

func TestEmptyScopeIsRefused(t *testing.T) {
	var ve *engine.ErrValue
	if err := (Scope{}).check(); !errors.As(err, &ve) {
		t.Errorf("got %v", err)
	}
}

func TestParentsFirst(t *testing.T) {
	id := func(s string) *string { return &s }
	got := ""
	for _, p := range parentsFirst([]*page{{ID: "c", ParentID: id("b")}, {ID: "x", ParentID: id("gone")}, {ID: "b", ParentID: id("a")}, {ID: "a"},
		{ID: "l", ParentID: id("m")}, {ID: "m", ParentID: id("l")}}) {
		got += p.ID
	}
	if got != "xabclm" {
		t.Errorf("order %s", got)
	}
}

func TestChunkIndexOf(t *testing.T) {
	for in, want := range map[string]any{"b_d_3": int64(3), "b_d_e_12": int64(12), "b_3": nil, "_d_3": nil, "b__3": nil, "b_d_x": nil, "": nil} {
		if got := chunkIndexOf(in); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

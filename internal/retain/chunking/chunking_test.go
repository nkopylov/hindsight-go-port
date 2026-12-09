package chunking

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"pgregory.net/rapid"
)

func validText(s string) bool { return utf8.ValidString(s) }

func intp(n int) *int { return &n }

func TestChunkTextExamples(t *testing.T) {
	cases := []struct {
		text string
		max  int
		opt  Options
		want []string
	}{
		{"", 300, Options{}, []string{""}},
		{"  short  ", 300, Options{}, []string{"  short  "}},
		{"One. Two. Three.", 8, Options{}, []string{"One. Two", ". Three."}},
		{"aaaa bbbb\n\ncccc", 9, Options{}, []string{"aaaa bbbb", "cccc"}},
		{"abcdefghij", 4, Options{}, []string{"abcd", "efgh", "ij"}},
		{"Привет мир. Ещё", 8, Options{}, []string{"Привет", "мир", ". Ещё"}},
		{`[{"a": 1}, {"b": 2}, {"c": 3}]`, 20, Options{}, []string{`[{"a": 1}, {"b": 2}]`, `[{"c": 3}]`}},
		{`[{"x": "ü", "x": NaN}, {"y": 1E400}]`, 10, Options{StructuredChunkSize: intp(30)}, []string{`[{"x": NaN}]`, `[{"y": Infinity}]`}},
		{"[ ]            ", 3, Options{}, []string{"[]"}},
		{"{\"a\": 1}\n\n{\"b\": 2}\r\n{\"c\": 3}", 18, Options{}, []string{"{\"a\": 1}\n{\"b\": 2}", "{\"c\": 3}"}},
		{`{"k": "v", "l": "w"}`, 10, Options{StructuredChunkSize: intp(30)}, []string{`{"k": "v", "l": "w"}`}},
	}
	for _, c := range cases {
		if got := ChunkText(c.text, c.max, c.opt); !slices.Equal(got, c.want) {
			t.Errorf("ChunkText(%q, %d) = %q, want %q", c.text, c.max, got, c.want)
		}
	}
}

func TestIterChunksStopsEarly(t *testing.T) {
	n := 0
	for range IterChunks(strings.Repeat("word ", 100), 10, Options{}) {
		n++
		if n == 2 {
			break
		}
	}
	if n != 2 {
		t.Fatalf("n = %d", n)
	}
}

func TestBuildChunkID(t *testing.T) {
	for _, c := range [][4]string{
		{"bank", "doc", "0", "bank_doc_0"},
		{"a", "b_c", "3", "a_b~5Fc_3"},
		{"a_b", "c", "3", "a~5Fb_c_3"},
		{"~", "~5F", "-1", "~7E_~7E5F_-1"},
	} {
		idx := map[string]int{"0": 0, "3": 3, "-1": -1}[c[2]]
		if got := BuildChunkID(c[0], c[1], idx); got != c[3] {
			t.Errorf("BuildChunkID(%q, %q, %d) = %q, want %q", c[0], c[1], idx, got, c[3])
		}
	}
	if got := ComputeChunkHash("hello"); got != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Errorf("ComputeChunkHash = %s", got)
	}
}

func isJSONArray(s string) bool {
	v, err := pyjson.LoadsString(s)
	if err != nil {
		return false
	}
	_, ok := v.([]any)
	return ok
}

func TestPropIdempotent(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		r := rand.New(rand.NewPCG(rapid.Uint64().Draw(t, "seed"), 1))
		a := genChunkArgs(r)
		text, maxChars := a["text"].(string), a["max_chars"].(int)
		opt := Options{}
		if v, ok := a["structured_chunk_size"]; ok {
			opt.StructuredChunkSize = intp(v.(int))
		}
		if v, ok := a["max_attachments_per_chunk"]; ok {
			opt.MaxAttachmentsPerChunk = intp(v.(int))
		}
		for _, c := range ChunkText(text, maxChars, opt) {
			if pyfmt.Len(c) > maxChars || isJSONArray(c) {
				continue
			}
			if got := ChunkText(c, maxChars, opt); !slices.Equal(got, []string{c}) {
				t.Fatalf("ChunkText(%q, %d) = %q, want the chunk itself (from %q)", c, maxChars, got, text)
			}
		}
	})
}

func TestPropOverflowHalvesRejoin(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		r := rand.New(rand.NewPCG(rapid.Uint64().Draw(t, "seed"), 2))
		chunk := genOverflowChunk(r)
		first, second, ok := SplitChunkForOutputRetry(chunk)
		if !ok {
			return
		}
		stripped := pyfmt.Strip(chunk)
		if v, err := pyjson.LoadsString(stripped); err == nil {
			if list, isList := v.([]any); isList {
				f, _ := pyjson.LoadsString(first)
				s, _ := pyjson.LoadsString(second)
				fl, sl := f.([]any), s.([]any)
				if len(list) >= 2 {
					joined, _ := pyjson.Dumps(append(fl, sl...), pyjson.Options{EnsureASCII: true})
					orig, _ := pyjson.Dumps(list, pyjson.Options{EnsureASCII: true})
					if joined != orig {
						t.Fatalf("halves %s + %s != %s", first, second, orig)
					}
					return
				}
				fc, _ := fl[0].(*pyjson.OrderedMap).Get("content")
				sc, _ := sl[0].(*pyjson.OrderedMap).Get("content")
				oc, _ := list[0].(*pyjson.OrderedMap).Get("content")
				if fc.(string)+sc.(string) != oc.(string) {
					t.Fatalf("content halves do not rejoin: %q + %q", fc, sc)
				}
				return
			}
		}
		if !strings.HasPrefix(stripped, first) || !strings.HasSuffix(stripped, second) {
			t.Fatalf("halves %q / %q are not prefix/suffix of %q", first, second, stripped)
		}
		gap := stripped[len(first) : len(stripped)-len(second)]
		if len(first)+len(second) > len(stripped) || (gap != "" && !pyfmt.IsSpace(gap)) {
			t.Fatalf("halves %q / %q leave non-space gap %q", first, second, gap)
		}
	})
}

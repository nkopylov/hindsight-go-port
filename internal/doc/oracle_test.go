//go:build oracle

package doc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"math/rand/v2"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var (
	words = []string{"Overview", "overview", "Over view", "Section", "preamble", "Preamble", "a-2", "A 2", "İstanbul",
		"\u212aelvin", "ß", "ΣΑΣ", "日本語", "😀", "x", "Rules", "rules!", "  padded  ", "a\u00a0b", "q'uote", "dq\"", "back\\slash",
		"tab\there", "e\u0301", "#hash", "- dash", "1.", "|", "`code`", "~", "\x7f", "\x01", "\u200b"}
	seps     = []string{"\n", "\n", "\n", "\n", "\n\n", "\r\n", "\r", "\v", "\f", "\x1c", "\x1d", "\x1e", "\u0085", "\u2028", "\u2029", "\n \n", "\n\t\n"}
	hSpaces  = []string{" ", " ", "  ", "\t", "\u00a0", "\u3000", "\x1f", "", "\u200b"}
	blankish = []string{"", " ", "\t", "\u00a0", "\u3000", "\x1f", "  \t "}
	fences   = []string{"```", "~~~", "```python", "  ```", "````", "~~", "\t~~~~", "\u00a0```", " ``` x", "~~~md"}
	sids     = []string{"preamble", "overview", "history", "section", "section-2", "s0", "Overview", "details", "h"}
	bids     = []string{"b1234abcd", "b1234abcd-2", "x", "bdeadbeef", "b0"}
)

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func phrase(r *rand.Rand, lo, hi int) string {
	n := lo + r.IntN(hi-lo+1)
	parts := make([]string, n)
	for i := range parts {
		parts[i] = pick(r, words)
	}
	return strings.Join(parts, pick(r, []string{" ", " ", "", "  "}))
}

func mdLine(r *rand.Rand) string {
	switch r.IntN(12) {
	case 0, 1:
		return strings.Repeat("#", 1+r.IntN(7)) + pick(r, hSpaces) + phrase(r, 0, 3) + pick(r, []string{"", " ", " #", "\t", "\u3000"})
	case 2:
		return pick(r, fences)
	case 3:
		return pick(r, blankish)
	case 4:
		return pick(r, []string{"| a | b |", "|---|---|", "| 1 | 2", "a | b |"})
	case 5:
		return pick(r, []string{"- ", "  - ", "1. ", "> ", "    "}) + phrase(r, 0, 3)
	default:
		return phrase(r, 0, 5)
	}
}

func genMD(r *rand.Rand, hi int) string {
	n := r.IntN(hi + 1)
	var b strings.Builder
	for i := range n {
		b.WriteString(mdLine(r))
		if i < n-1 {
			b.WriteString(pick(r, seps))
		} else {
			b.WriteString(pick(r, []string{"", "\n", "\n\n"}))
		}
	}
	return b.String()
}

func genBlockText(r *rand.Rand) string {
	switch r.IntN(6) {
	case 0:
		return pick(r, blankish)
	case 1, 2:
		return phrase(r, 0, 6)
	default:
		return genMD(r, 5)
	}
}

func genDoc(r *rand.Rand) Document {
	d := NewDocument([]Section{})
	for range r.IntN(5) {
		s := Section{ID: pick(r, sids), Heading: pick(r, []string{"", " ", "Overview", "## Kept hashes", phrase(r, 1, 3)}), Level: 1 + r.IntN(6), Blocks: []Block{}}
		for range r.IntN(4) {
			s.Blocks = append(s.Blocks, Block{ID: pick(r, bids), Text: genBlockText(r)})
		}
		d.Sections = append(d.Sections, s)
	}
	return d
}

func bigTen(e int64) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(e), nil) }

func jvalue(r *rand.Rand) any {
	switch r.IntN(10) {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		return int64(r.IntN(9) - 2)
	case 3:
		return pick(r, []float64{0, 1.5, -0.5, 2.0, 1e300, 3.7})
	case 4:
		return []any{}
	case 5:
		return []any{phrase(r, 0, 2), int64(1)}
	case 6:
		return pyjson.NewOrderedMap()
	case 7:
		return obj("text", phrase(r, 0, 20))
	case 8:
		return bigTen(25)
	}
	return phrase(r, 0, 3)
}

func genLevel(r *rand.Rand) any {
	if r.IntN(3) == 0 {
		return jvalue(r)
	}
	return pick(r, []any{nil, int64(0), int64(2), int64(9), int64(-1), "x", "3", " 4 ", "٣", "1_0", "_1", "1__0", "+5", "- 3",
		"-2", "0", "7\u2028", "\x1c5\x1c", "７", "𝟑", "99999999999999999999", "3.0", 2.7, -0.5, 6.9, true, false, int64(1), int64(6)})
}

func genSection(r *rand.Rand) any {
	if r.IntN(20) == 0 {
		return jvalue(r)
	}
	m := pyjson.NewOrderedMap()
	if r.IntN(5) != 0 {
		h := any(pick(r, []string{"", " ", "## H", "  ### Deep ##", "#", "Overview", "preamble"}))
		if r.IntN(3) == 0 {
			h = phrase(r, 1, 3)
		} else if r.IntN(6) == 0 {
			h = jvalue(r)
		}
		m.Set("heading", h)
	}
	if r.IntN(4) != 0 {
		m.Set("level", genLevel(r))
	}
	if r.IntN(8) != 0 {
		var blocks any
		switch r.IntN(8) {
		case 0:
			blocks = jvalue(r)
		case 1:
			blocks = genMD(r, 6)
		default:
			list := []any{}
			for range r.IntN(4) {
				if r.IntN(12) == 0 {
					list = append(list, jvalue(r))
				} else {
					list = append(list, genBlockText(r))
				}
			}
			blocks = list
		}
		m.Set("blocks", blocks)
	}
	if r.IntN(15) == 0 {
		m.Set("extra", int64(1))
	}
	return m
}

func genPayload(r *rand.Rand) *pyjson.OrderedMap {
	switch r.IntN(12) {
	case 0:
		return obj("sections", jvalue(r))
	case 1:
		return pyjson.NewOrderedMap()
	case 2, 3:
		s, ok := genSection(r).(*pyjson.OrderedMap)
		if !ok {
			s = pyjson.NewOrderedMap()
		}
		if _, has := s.Get("blocks"); !has || r.IntN(2) == 0 {
			s.Set("blocks", []any{genBlockText(r)})
		}
		if r.IntN(5) == 0 {
			s.Set("sections", []any{})
		}
		return s
	}
	list := []any{}
	for range r.IntN(5) {
		list = append(list, genSection(r))
	}
	return obj("sections", list)
}

func genStored(r *rand.Rand) any {
	d := genDoc(r).ModelDump()
	switch r.IntN(14) {
	case 0:
		return nil
	case 1:
		return pyjson.NewOrderedMap()
	case 2:
		return obj("version", int64(1), "sections", []any{})
	case 3:
		return obj("version", int64(2), "sections", "bad")
	case 4:
		d.Set("version", pick(r, []any{"2", 2.0, true, int64(3), nil, 2.5}))
	case 5:
		d.Set("extra", int64(1))
	case 6:
		return obj("sections", []any{})
	case 7, 8:
		secs, _ := get(d, "sections").([]any)
		if len(secs) > 0 {
			s := secs[r.IntN(len(secs))].(*pyjson.OrderedMap)
			k := pick(r, []string{"id", "heading", "level", "blocks", "extra"})
			s.Set(k, pick(r, []any{nil, int64(3), " 4.0 ", "\u00a03", "3\x1c", "x", true, false, 2.0, 2.5, "", []any{}, pyjson.NewOrderedMap(),
				"+5", "-1", "0006", "6.", "7", []any{obj("id", "b", "text", "t", "x", int64(1))}, []any{obj("id", int64(1), "text", "t")},
				[]any{obj("text", "t")}}))
		}
	case 9:
		return phrase(r, 0, 2)
	}
	return d
}

type ocase struct {
	args any
	want func() (any, error)
}

func errClass(err error) (string, string) {
	var inv *SectionsInvalidError
	var pe *pyval.Exception
	switch {
	case errors.As(err, &inv):
		return "DocumentSectionsInvalidError", err.Error()
	case errors.As(err, &pe):
		return pe.Class, pe.Msg
	}
	return fmt.Sprintf("%T", err), err.Error()
}

func raw(v any) json.RawMessage {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return json.RawMessage(s)
}

func normalize(b []byte) (any, error) {
	var v any
	err := json.Unmarshal(b, &v)
	return v, err
}

func runOracle(t *testing.T, fn string, gen func(r *rand.Rand) ocase) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 3})
	r, n := oracletest.Rand(t), oracletest.N()
	const chunk = 100_000
	mismatches, raised := 0, 0
	for lo := 0; lo < n; lo += chunk {
		m := min(chunk, n-lo)
		cases := make([]ocase, m)
		calls := make([]oracle.BatchCall, m)
		for i := range m {
			cases[i] = gen(r)
			calls[i] = oracle.BatchCall{Fn: fn, Args: cases[i].args}
		}
		res, err := pool.CallMany(context.Background(), calls, 500)
		if err != nil {
			t.Fatalf("oracle: %v", err)
		}
		for i, py := range res {
			got, gerr := cases[i].want()
			msg := ""
			var oe *oracle.Error
			switch {
			case py.Err != nil && !errors.As(py.Err, &oe):
				msg = "oracle failure " + py.Err.Error()
			case py.Err != nil && gerr == nil:
				msg = fmt.Sprintf("python raised %s: %s; go answered", oe.Class, oe.Msg)
			case py.Err != nil:
				raised++
				if c, m := errClass(gerr); c != oe.Class || m != oe.Msg {
					msg = fmt.Sprintf("python raised %s: %q\ngo     raised %s: %q", oe.Class, oe.Msg, c, m)
				}
			case gerr != nil:
				c, m := errClass(gerr)
				msg = fmt.Sprintf("go raised %s: %q; python answered %.300s", c, m, py.Raw)
			default:
				pv, err1 := normalize(py.Raw)
				gv, err2 := normalize(raw(got))
				if err1 != nil || err2 != nil || !reflect.DeepEqual(pv, gv) {
					msg = fmt.Sprintf("python %s\ngo     %s", py.Raw, raw(got))
				}
			}
			if msg != "" {
				mismatches++
				if mismatches <= 10 {
					a, _ := json.Marshal(calls[i].Args)
					t.Errorf("case %d %s(%.600s):\n%s", lo+i, fn, a, msg)
				}
			}
		}
		if mismatches > 10 {
			t.Fatalf("stopping after %d mismatches", mismatches)
		}
	}
	t.Logf("%s: %d cases, %d raised, %d mismatches", fn, n, raised, mismatches)
}

func ids(r *rand.Rand) []string {
	out := []string{}
	for range r.IntN(4) {
		out = append(out, pick(r, append(bids, "section", "section-2", "overview", "a-2")))
	}
	return out
}

func set(xs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func TestOracle(t *testing.T) {
	targets := []struct {
		name, fn string
		gen      func(r *rand.Rand) ocase
	}{
		{"SplitSlugify", "doc.slugify_heading", func(r *rand.Rand) ocase {
			h := phrase(r, 0, 4)
			return ocase{map[string]any{"heading": h}, func() (any, error) { return SlugifyHeading(h), nil }}
		}},
		{"SplitUniqueID", "doc.make_unique_id", func(r *rand.Rand) ocase {
			base, ex := pick(r, []string{"section", "overview", "a-2", "", "b1234abcd"}), ids(r)
			return ocase{map[string]any{"base": base, "existing": ex}, func() (any, error) { return MakeUniqueID(base, set(ex)), nil }}
		}},
		{"SplitBlockID", "doc.make_block_id", func(r *rand.Rand) ocase {
			text := genBlockText(r)
			ex := []string{}
			if r.IntN(3) == 0 {
				ex = append(ex, MakeBlockID(text, nil))
				if r.IntN(2) == 0 {
					ex = append(ex, ex[0]+"-2")
				}
			}
			return ocase{map[string]any{"text": text, "existing": ex}, func() (any, error) { return MakeBlockID(text, set(ex)), nil }}
		}},
		{"RenderNormalize", "doc.normalize_block_text", func(r *rand.Rand) ocase {
			text := genMD(r, 6)
			return ocase{map[string]any{"text": text}, func() (any, error) { return NormalizeBlockText(text), nil }}
		}},
		{"RenderSection", "doc.render_section", func(r *rand.Rand) ocase {
			d := genDoc(r)
			if len(d.Sections) == 0 {
				d.Sections = []Section{{ID: "s", Level: 2, Blocks: []Block{}}}
			}
			s := d.Sections[0]
			dumped := get(NewDocument([]Section{s}).ModelDump(), "sections").([]any)[0]
			return ocase{map[string]any{"section": raw(dumped)}, func() (any, error) { return RenderSection(s), nil }}
		}},
		{"RenderDocument", "doc.render_document", func(r *rand.Rand) ocase {
			d := genDoc(r)
			return ocase{map[string]any{"document": raw(d.ModelDump())}, func() (any, error) { return RenderDocument(d), nil }}
		}},
		{"Split", "doc.split_markdown", func(r *rand.Rand) ocase {
			md := genMD(r, 16)
			return ocase{map[string]any{"markdown": md}, func() (any, error) { return SplitMarkdown(md).ModelDump(), nil }}
		}},
		{"Promote", "doc.promote_embedded_headings", func(r *rand.Rand) ocase {
			d := genDoc(r)
			res := ids(r)
			return ocase{map[string]any{"document": raw(d.ModelDump()), "reserved_ids": res}, func() (any, error) {
				reserved := set(res)
				out := PromoteEmbeddedHeadings(d.Clone(), reserved)
				keys := make([]string, 0, len(reserved))
				for k := range reserved {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				return obj("document", out.ModelDump(), "reserved_ids", toAny(keys)), nil
			}}
		}},
		{"FromSections", "doc.document_from_sections", func(r *rand.Rand) ocase {
			p := genPayload(r)
			return ocase{map[string]any{"payload": raw(p)}, func() (any, error) {
				d, err := DocumentFromSections(p)
				if err != nil {
					return nil, err
				}
				return d.ModelDump(), nil
			}}
		}},
		{"CanonicalDocument", "doc.canonical_document", func(r *rand.Rand) ocase {
			md := genMD(r, 16)
			return ocase{map[string]any{"markdown": md}, func() (any, error) { return CanonicalDocument(md).ModelDump(), nil }}
		}},
		{"CanonicalFromStored", "doc.structured_document_from_stored", func(r *rand.Rand) ocase {
			s, md := genStored(r), genMD(r, 8)
			return ocase{map[string]any{"stored": raw(s), "markdown": md}, func() (any, error) { return FromStored(s, md).ModelDump(), nil }}
		}},
		{"Dump", "doc.model_dump_json", func(r *rand.Rand) ocase {
			if r.IntN(2) == 0 {
				md := genMD(r, 16)
				return ocase{map[string]any{"markdown": md}, func() (any, error) { return CanonicalDocument(md).ModelDumpJSON(), nil }}
			}
			d := genDoc(r)
			return ocase{map[string]any{"document": raw(d.ModelDump())}, func() (any, error) { return d.ModelDumpJSON(), nil }}
		}},
	}
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) { runOracle(t, tg.fn, tg.gen) })
	}
}

func toAny(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

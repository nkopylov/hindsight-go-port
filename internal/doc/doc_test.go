package doc

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var markdownCorpus = map[string]string{
	"paragraph":                   "## S\n\nA sentence.\n",
	"multi_line_paragraph":        "## S\n\nA sentence.\nAnother sentence.\n",
	"hard_line_break":             "## S\n\nline one  \nline two\n",
	"bullets":                     "## S\n\n- one\n- two\n",
	"nested_bullets":              "## S\n\n- top\n  - child\n    - grandchild\n- second\n",
	"bullet_continuation":         "## S\n\n- item one\n  continued line of item one\n- item two\n",
	"ordered_from_five":           "## S\n\n5. five\n6. six\n",
	"ordered_paren":               "## S\n\n1) one\n2) two\n",
	"mixed_list":                  "## S\n\n- bullet\n1. ordered\n",
	"task_list":                   "## S\n\n- [ ] todo\n- [x] done\n",
	"blockquote":                  "## S\n\n> quoted line one\n> quoted line two\n",
	"horizontal_rule":             "## S\n\npara a\n\n---\n\npara b\n",
	"setext_heading":              "Title\n=====\n\nbody\n",
	"html_block":                  "## S\n\n<details>\n<summary>x</summary>\ntext\n</details>\n",
	"indented_code":               "## S\n\n    def f():\n        return 1\n",
	"fenced_code":                 "## S\n\n```python\ndef f():\n\n    return {\"a\": 1}\n```\n",
	"fenced_code_with_heading":    "## S\n\n```\n# not a heading\n```\n",
	"table":                       "## S\n\n| a | b |\n| --- | --- |\n| 1 | 2 |\n",
	"table_aligned":               "## S\n\n| a | b |\n|:--|--:|\n| 1 | 2 |\n",
	"table_no_trailing_pipe":      "## S\n\n| a | b |\n|---|---|\n| 1 | 2\n",
	"table_no_leading_pipe":       "## S\n\n| a | b |\n|---|---|\na | 1 | 2 |\n",
	"table_single_dash_separator": "## S\n\n| a | b |\n| - | - |\n| 1 | 2 |\n",
	"table_pipe_in_cell":          "## S\n\n| a | b |\n| --- | --- |\n| `x \\| y` | 2 |\n",
	"preamble":                    "Intro prose.\n\n## S\n\nbody\n",
	"many_sections":               "# T\n\nlead\n\n## A\n\na body\n\n### B\n\nb body\n",
	"unicode":                     "## 概要\n\n日本語のテキスト。\n",
}

func significantLines(md string) []string {
	var out []string
	for _, l := range pyfmt.SplitLines(md, false) {
		if !blank(l) {
			out = append(out, l)
		}
	}
	return out
}

func TestSplitFidelity(t *testing.T) {
	for name, md := range markdownCorpus {
		once := RenderDocument(SplitMarkdown(md))
		if !slices.Equal(significantLines(once), significantLines(md)) {
			t.Errorf("%s: significant lines changed:\n%q\n%q", name, md, once)
		}
		if twice := RenderDocument(SplitMarkdown(once)); twice != once {
			t.Errorf("%s: render of split not idempotent:\n%q\n%q", name, once, twice)
		}
		if strings.HasPrefix(name, "table") && !strings.Contains(once, pyfmt.Strip(md)) {
			t.Errorf("%s: table not kept verbatim: %q", name, once)
		}
	}
}

func shape(d Document) [][2]string {
	var out [][2]string
	for _, s := range d.Sections {
		texts := make([]string, len(s.Blocks))
		for i, b := range s.Blocks {
			texts[i] = b.Text
		}
		out = append(out, [2]string{s.ID + "|" + s.Heading, strings.Join(texts, "\x00")})
	}
	return out
}

func TestIDs(t *testing.T) {
	for in, want := range map[string]string{"Purpose": "purpose", "Stop Conditions": "stop-conditions",
		"Inputs / Context !": "inputs-context", "???": "section", "İx": "i-x", "\u212a": "k"} {
		if got := SlugifyHeading(in); got != want {
			t.Errorf("SlugifyHeading(%q) = %q, want %q", in, got, want)
		}
	}
	if got := MakeUniqueID("rules", map[string]bool{"rules": true, "rules-2": true}); got != "rules-3" {
		t.Errorf("MakeUniqueID = %q", got)
	}
	first := MakeBlockID("same", map[string]bool{})
	if !strings.HasPrefix(first, "b") || len(first) != 9 {
		t.Errorf("MakeBlockID = %q", first)
	}
	if got := MakeBlockID("same", map[string]bool{first: true}); got != first+"-2" {
		t.Errorf("duplicate block id = %q", got)
	}
	d := SplitMarkdown("## S\n\nrepeated\n\nrepeated\n")
	if ids := []string{d.Sections[0].Blocks[0].ID, d.Sections[0].Blocks[1].ID}; ids[0] == ids[1] {
		t.Errorf("identical blocks share id %v", ids)
	}
}

func TestSplit(t *testing.T) {
	d := SplitMarkdown(markdownCorpus["many_sections"])
	var got []string
	for _, s := range d.Sections {
		got = append(got, s.ID+":"+string(rune('0'+s.Level)))
	}
	if !slices.Equal(got, []string{"t:1", "a:2", "b:3"}) {
		t.Errorf("sections %v", got)
	}
	if d := SplitMarkdown(markdownCorpus["preamble"]); d.Sections[0].ID != "preamble" || d.Sections[0].Heading != "" || d.Sections[0].Blocks[0].Text != "Intro prose." {
		t.Errorf("preamble %+v", d.Sections[0])
	}
	if d := SplitMarkdown("## Rules\n\na\n\n## Rules\n\nb\n"); d.Sections[1].ID != "rules-2" {
		t.Errorf("duplicate headings %+v", d.Sections)
	}
	if d := SplitMarkdown(markdownCorpus["fenced_code"]); len(d.Sections[0].Blocks) != 1 {
		t.Errorf("fence split %+v", d.Sections[0].Blocks)
	}
	if d := SplitMarkdown("## S\n\n~~~\na\n\nb\n~~~\n"); len(d.Sections[0].Blocks) != 1 {
		t.Errorf("tilde fence split %+v", d.Sections[0].Blocks)
	}
	if len(SplitMarkdown("   \n\n  \n").Sections) != 0 || len(SplitMarkdown("").Sections) != 0 {
		t.Error("blank markdown has sections")
	}
	if got := RenderDocument(SplitMarkdown("## Empty\n")); got != "## Empty\n" {
		t.Errorf("heading only %q", got)
	}
	if got := RenderDocument(SplitMarkdown("## S\n\n\n\na\n\n\n\nb\n")); got != "## S\n\na\n\nb\n" {
		t.Errorf("blank runs %q", got)
	}
	if d := SplitMarkdown("a\x1c# H\u2028b\r\nc"); len(d.Sections) != 2 || d.Sections[1].Blocks[0].Text != "b\nc" {
		t.Errorf("splitlines breaks %+v", d.Sections)
	}
	if d := SplitMarkdown("####### seven\n#\tTab\n#\u00a0nbsp\n#nospace"); len(d.Sections) != 3 || d.Sections[2].Heading != "nbsp" {
		t.Errorf("heading rule %+v", d.Sections)
	}
}

func TestPromoteEmbeddedHeadings(t *testing.T) {
	d := SplitMarkdown("## Constraints\n\nBudget is 200ms.\n\n## Procedure\n\n1. Step\n")
	d.Sections[0].Blocks = append(d.Sections[0].Blocks, Block{ID: "bx", Text: "### History\n\n- 6 Nov: schema errors name the field"})
	reserved := d.BlockIDs()
	out := PromoteEmbeddedHeadings(d, reserved)
	if !slices.Equal(shape(out), shape(SplitMarkdown(RenderDocument(out)))) {
		t.Errorf("structure differs from render:\n%v\n%v", shape(out), shape(SplitMarkdown(RenderDocument(out))))
	}
	if out.Sections[0].Blocks[0].ID != d.Sections[0].Blocks[0].ID {
		t.Error("untouched block lost its id")
	}
	fenced := SplitMarkdown("## Example\n\nIntro.\n")
	fenced.Sections[0].Blocks = append(fenced.Sections[0].Blocks, Block{ID: "by", Text: "```md\n# not a heading\n```"})
	if got := PromoteEmbeddedHeadings(fenced, fenced.BlockIDs()); len(got.Sections) != 1 {
		t.Errorf("fenced heading promoted: %+v", got.Sections)
	}
}

func obj(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func TestDocumentFromSections(t *testing.T) {
	d, err := DocumentFromSections(obj("sections", []any{obj("heading", "Overview", "level", int64(2), "blocks", []any{"Intro.", "### Details\n\nMore."})}))
	if err != nil {
		t.Fatal(err)
	}
	if got := shape(d); len(got) != 2 || got[0] != [2]string{"overview|Overview", "Intro."} || got[1] != [2]string{"details|Details", "More."} {
		t.Errorf("shape %v", got)
	}
	d, err = DocumentFromSections(obj("heading", "## Solo", "level", "9", "blocks", []any{"a\n\nb"}))
	if err != nil || len(d.Sections) != 1 || d.Sections[0].Level != 6 || d.Sections[0].Heading != "Solo" || len(d.Sections[0].Blocks) != 2 {
		t.Errorf("bare section: %+v %v", d, err)
	}
	_, err = DocumentFromSections(obj("sections", []any{int64(5), obj("blocks", []any{obj("text", "obj")})}))
	var inv *SectionsInvalidError
	if !errors.As(err, &inv) || err.Error() != "sections[0]: expected an object with heading/level/blocks, got int; "+
		"sections[1].blocks[0]: expected a markdown string, got dict ({'text': 'obj'}) — write the markdown itself, not an object wrapping it" {
		t.Errorf("error %v", err)
	}
	if _, err := DocumentFromSections(obj("sections", []any{obj("level", math.Inf(1))})); err == nil {
		t.Error("infinite level accepted")
	}
}

func TestFromStored(t *testing.T) {
	d := SplitMarkdown("## S\n\nbody\n")
	stored, err := pyjson.LoadsString(d.ModelDumpJSON())
	if err != nil {
		t.Fatal(err)
	}
	if got := FromStored(stored, "## Other\n\nignored\n"); got.ModelDumpJSON() != d.ModelDumpJSON() {
		t.Errorf("valid v2 not used: %s", got.ModelDumpJSON())
	}
	for _, s := range []any{nil, obj("version", int64(2), "sections", "nonsense"), obj("version", int64(1), "sections", []any{}),
		obj("version", "2", "sections", []any{}), obj("version", int64(2), "sections", []any{}, "x", int64(1))} {
		if got := RenderDocument(FromStored(s, "## S\n\nbody\n")); got != "## S\n\nbody\n" {
			t.Errorf("fallback for %v: %q", s, got)
		}
	}
	lax := obj("version", 2.0, "sections", []any{obj("id", "s", "level", " 3.00\u3000", "blocks", []any{obj("id", "b", "text", "t")})})
	if got := FromStored(lax, ""); got.Sections[0].Level != 3 || got.Version != 2 {
		t.Errorf("lax coercion %+v", got)
	}
}

func TestModelDumpJSON(t *testing.T) {
	d := NewDocument([]Section{{ID: "a\u2028\x7f\x01\x1f\"\\/é😀\t\b\f", Heading: "h", Level: 2, Blocks: []Block{}}})
	want := `{"version":2,"sections":[{"id":"a` + "\u2028\x7f" + `\u0001\u001f\"\\/é😀\t\b\f","heading":"h","level":2,"blocks":[]}]}`
	if got := d.ModelDumpJSON(); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func genMarkdown(t *rapid.T) string {
	line := rapid.OneOf(
		rapid.SampledFrom([]string{"", " ", "\t", "```", "~~~", "```go", "  ```", "| a | b |", "|---|---|", "- x", "  - y", "> q", "    code", "line  "}),
		rapid.Map(rapid.SampledFrom([]string{"#", "##", "###", "######", "#######"}), func(h string) string { return h + " Heading" }),
		rapid.StringMatching(`[a-zA-Z #|\-*é日😀]{0,12}`),
	)
	lines := rapid.SliceOfN(line, 0, 20).Draw(t, "lines")
	sep := rapid.SampledFrom([]string{"\n", "\n", "\n", "\r\n", "\r", "\x1c", "\u2028", "\u0085", "\n\n"})
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteString(sep.Draw(t, "sep"))
		}
		b.WriteString(l)
	}
	return b.String()
}

func TestRoundTripProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		md := genMarkdown(t)
		for _, d := range []Document{SplitMarkdown(md), CanonicalDocument(md).Structure} {
			r := RenderDocument(d)
			if again := RenderDocument(SplitMarkdown(r)); again != r {
				t.Fatalf("render(split(render(d))) != render(d)\n%q\n%q", r, again)
			}
		}
	})
}

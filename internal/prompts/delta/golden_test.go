package delta

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const goldenDir = "../../../testdata/prompts"

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func encoding(t testing.TB) *tokenizer.Encoding {
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func intPtr(v any) *int {
	n, ok := v.(int64)
	if !ok {
		return nil
	}
	i := int(n)
	return &i
}

func facts(v any) []Fact {
	var out []Fact
	l, _ := v.([]any)
	for _, x := range l {
		m := x.(*pyjson.OrderedMap)
		out = append(out, Fact{ID: str(get(m, "id")), Type: str(get(m, "type")), Text: str(get(m, "text"))})
	}
	return out
}

func render(t testing.TB, builder string, a *pyjson.OrderedMap) string {
	enc := encoding(t)
	switch builder {
	case "delta.structured_delta_prompt":
		return StructuredDeltaPrompt(enc, DeltaPrompt{
			CurrentDocumentJSON: str(get(a, "current_document_json")),
			SupportingFacts:     facts(get(a, "supporting_facts")),
			SourceQuery:         str(get(a, "source_query")),
			MaxOutputTokens:     intPtr(get(a, "max_output_tokens")),
			MaxInputTokens:      intPtr(get(a, "max_input_tokens")),
			DocumentTokens:      intPtr(get(a, "document_tokens")),
			DocumentBudget:      intPtr(get(a, "document_budget")),
		})
	case "delta.structured_retraction_prompt":
		return StructuredRetractionPrompt(enc, RetractionPrompt{
			CurrentDocumentJSON: str(get(a, "current_document_json")),
			RetractedFacts:      facts(get(a, "retracted_facts")),
			SurvivingFacts:      facts(get(a, "surviving_facts")),
			SourceQuery:         str(get(a, "source_query")),
			MaxOutputTokens:     intPtr(get(a, "max_output_tokens")),
			MaxInputTokens:      intPtr(get(a, "max_input_tokens")),
		})
	}
	t.Fatalf("unknown builder %s", builder)
	return ""
}

func firstDiff(want, got []byte) string {
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	lo := max(0, i-80)
	return fmt.Sprintf("first difference at byte %d (want %d bytes, got %d)\nwant: %q\n got: %q",
		i, len(want), len(got), want[lo:min(len(want), i+80)], got[lo:min(len(got), i+80)])
}

// TestGolden renders every M.DELTA_USER and M.RETRACT_USER case of testdata/prompts/cases.jsonl and
// requires the budget branches (document EXCEEDED, >=80%, output budget, truncation) to be among them.
func TestGolden(t *testing.T) {
	f, err := os.Open(filepath.Join(goldenDir, "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	counts := map[string]int{}
	for sc.Scan() {
		c := must(pyjson.Loads(sc.Bytes())).(*pyjson.OrderedMap)
		builder := get(c, "builder").(string)
		if builder != "delta.structured_delta_prompt" && builder != "delta.structured_retraction_prompt" {
			continue
		}
		id := get(c, "id").(string)
		want := must(os.ReadFile(filepath.Join(goldenDir, "golden", id+".out")))
		counts[builder]++
		for marker, branch := range map[string]string{
			"## Document budget (EXCEEDED)\n": "exceeded", "## Document budget\n": "near", "## Output budget\n": "output",
			"truncated to fit the model": "truncated",
		} {
			if strings.Contains(string(want), marker) {
				counts[builder+"/"+branch]++
			}
		}
		t.Run(id, func(t *testing.T) {
			got := render(t, builder, get(c, "args").(*pyjson.OrderedMap))
			if !bytes.Equal([]byte(got), want) {
				t.Errorf("mismatch\n%s", firstDiff(want, []byte(got)))
			}
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"delta.structured_delta_prompt", "delta.structured_delta_prompt/exceeded",
		"delta.structured_delta_prompt/near", "delta.structured_delta_prompt/output", "delta.structured_delta_prompt/truncated",
		"delta.structured_retraction_prompt", "delta.structured_retraction_prompt/output",
		"delta.structured_retraction_prompt/truncated"} {
		if counts[b] == 0 {
			t.Errorf("no %s cases", b)
		}
	}
	t.Logf("cases: %v", counts)
}

func TestGoldenSystemPrompts(t *testing.T) {
	for _, c := range []struct{ got, head string }{
		{StructuredDeltaSystemPrompt, "You are integrating *new information* into an existing structured document."},
		{StructuredRetractionSystemPrompt, "You are removing *retracted information* from an existing structured document."},
	} {
		if !strings.HasPrefix(c.got, c.head) {
			t.Errorf("system prompt starts %.80q, want %q", c.got, c.head)
		}
	}
	if len(StructuredDeltaSystemPrompt) != 13830 || len(StructuredRetractionSystemPrompt) != 4292 {
		t.Errorf("system prompt sizes %d, %d; want 13830, 4292", len(StructuredDeltaSystemPrompt), len(StructuredRetractionSystemPrompt))
	}
	if !strings.Contains(StructuredDeltaSystemPrompt, "``occurred`` is when the event") {
		t.Error("the system prompt does not explain the fact dates")
	}
}

func TestDeltaFactLinesShowTheirDates(t *testing.T) {
	enc := encoding(t)
	prompt := StructuredDeltaPrompt(enc, DeltaPrompt{CurrentDocumentJSON: `{"sections": []}`, SourceQuery: "topic?",
		SupportingFacts: []Fact{
			{ID: "a", Text: "HWC is 250 litres", Type: "observation", OccurredStart: "2014-03-01T00:00:00+00:00",
				OccurredEnd: "2014-03-02T00:00:00+00:00", MentionedAt: "2014-03-05T10:00:00+00:00"},
			{ID: "b", Text: "HWC is 180 litres", Type: "world", MentionedAt: "2013-07-01T00:00:00+00:00"},
			{ID: "c", Text: "no dates", Type: "world"},
		}})
	for _, want := range []string{
		"- [observation:a] (occurred 2014-03-01 to 2014-03-02; mentioned 2014-03-05 10:00) HWC is 250 litres",
		"- [world:b] (mentioned 2013-07-01) HWC is 180 litres", "- [world:c] no dates"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("no %q in the prompt", want)
		}
	}
}

func TestDeltaFactDatesAreInTheBankZone(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	prompt := StructuredDeltaPrompt(encoding(t), DeltaPrompt{CurrentDocumentJSON: `{"sections": []}`, SourceQuery: "topic?",
		SupportingFacts: []Fact{{ID: "a", Text: "x", Type: "world", MentionedAt: "2013-07-01T00:00:00+00:00"}}, TZ: shanghai})
	if !strings.Contains(prompt, "- [world:a] (mentioned 2013-07-01 08:00) x") {
		t.Error(prompt)
	}
}

func TestDeltaPromptAsksForAReReadOfTheOpeningSummary(t *testing.T) {
	prompt := StructuredDeltaPrompt(encoding(t), DeltaPrompt{CurrentDocumentJSON: `{"sections": []}`, SourceQuery: "topic?"})
	tail := prompt[strings.Index(prompt, "## Task"):]
	if !strings.Contains(tail, "summary (section 'preamble' if there is one, else the first section)") ||
		strings.Index(tail, "re-read CURRENT DOCUMENT") > strings.Index(tail, "Facts arrive out of date order") {
		t.Error(tail)
	}
}

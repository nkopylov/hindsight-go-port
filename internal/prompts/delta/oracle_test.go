//go:build oracle

package delta

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

var (
	words = []string{"alpha", "the", "Anna", "Siemens", "Привет", "мир", "日本語", "naïve", "Straße", "🧠", "👨\u200d👩\u200d👧",
		"{x}", "{{y}}", "{source_query}", "{fitted.facts}", "{", "}", "`code`", "a|b", "\t", " ", "  ", "\ufeff", "\u200b",
		"'q'", `"dq"`, `back\slash`, "<|endoftext|>", "<|fim_prefix|>", "\x07", "\x7f", "\u2028", "\r\n", "\n", "\r",
		"\x1c", "\u0085", "\u00a0", "f1", "é", "e\u0301", "✅/❌", "## Heading", "- item", "| a | b |", "0123456789",
		`{"id":"b1","text":"x"}`, "word word word word word word", "Lorem ipsum dolor sit amet,"}
	pool *oracle.Pool
)

func pick[T any](r *rand.Rand, l []T) T { return l[r.IntN(len(l))] }

func text(r *rand.Rand, lo, hi int) string {
	n := lo + r.IntN(hi-lo+1)
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 && r.IntN(4) > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(pick(r, words))
	}
	return b.String()
}

// longText draws a length that crosses every budget floor of the fitter (256, 512, 1024 tokens).
func longText(r *rand.Rand) string {
	switch r.IntN(6) {
	case 0:
		return ""
	case 1:
		return text(r, 0, 20)
	case 2:
		return text(r, 100, 600)
	case 3:
		return text(r, 600, 2500)
	case 4:
		return text(r, 2500, 7000)
	}
	return strings.Repeat(text(r, 1, 4), 1+r.IntN(3000))
}

func maxInput(r *rand.Rand) int {
	if r.IntN(3) == 0 {
		return r.IntN(30000) - 100
	}
	return pick(r, []int{-5, 0, 1, 8, 100, 511, 512, 1000, 2000, 2048, 3000, 4096, 5000, 8000, 32768, 24000})
}

func optInt(r *rand.Rand) any {
	if r.IntN(3) == 0 {
		return nil
	}
	return int64(pick(r, []int{-1, 0, 1, 799, 800, 801, 999, 1000, 1001, 1200, 2048, 4096}) + r.IntN(3) - 1)
}

func ptr(v any) *int {
	if v == nil {
		return nil
	}
	i := int(v.(int64))
	return &i
}

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func genFacts(r *rand.Rand) ([]any, []Fact) {
	n := pick(r, []int{0, 0, 1, 2, 5, 20, 200})
	raw, out := []any{}, []Fact{}
	for i := 0; i < n; i++ {
		m, f := pyjson.NewOrderedMap(), Fact{}
		if r.IntN(5) > 0 {
			f.ID = pick(r, []string{"f1", "", "3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c", text(r, 1, 2)})
			m.Set("id", f.ID)
		}
		if r.IntN(5) > 0 {
			f.Type = pick(r, []string{"world", "experience", "observation", "", text(r, 1, 1)})
			m.Set("type", f.Type)
		}
		switch r.IntN(6) {
		case 0:
		case 1:
			m.Set("text", nil)
		default:
			f.Text = text(r, 0, 60)
			m.Set("text", f.Text)
		}
		if r.IntN(4) == 0 {
			m.Set("context", text(r, 0, 3))
		}
		for _, d := range []struct {
			key string
			dst *any
		}{{"occurred_start", &f.OccurredStart}, {"occurred_end", &f.OccurredEnd}, {"mentioned_at", &f.MentionedAt}} {
			if r.IntN(3) == 0 {
				continue
			}
			v := genDate(r)
			m.Set(d.key, v)
			*d.dst = v
		}
		raw, out = append(raw, m), append(out, f)
	}
	return raw, out
}

var dateValues = []any{nil, "", "yesterday", int64(0), int64(5), false, true, "2024-03-01", "2024-03-01T00:00:00",
	"2024-03-01T23:59:59", "2024-03-01T23:59:59+00:00", "2024-03-01T00:00:00Z", "2014-03-05T10:00:00+00:00",
	"2024-12-31T22:30:00-05:00", "2024-06-30T16:00:00.123456+00:00", "2024-02-29T00:00:00+05:30", "2024-02-30T00:00:00",
	"2024-03-01T12:00:00+0200", "2024-03-01 07:15", "20240301T0715", "2024-W09-5T10:00"}

func genDate(r *rand.Rand) any {
	if r.IntN(3) == 0 {
		return fmt.Sprintf("20%02d-%02d-%02dT%02d:%02d:00+%02d:%02d", r.IntN(30), 1+r.IntN(12), 1+r.IntN(28),
			r.IntN(24), pick(r, []int{0, 0, 30, 59, 17}), r.IntN(14), pick(r, []int{0, 30, 45}))
	}
	return pick(r, dateValues)
}

var zones = []string{"", "UTC", "Asia/Shanghai", "America/New_York", "Asia/Kolkata", "Pacific/Chatham", "Europe/Berlin"}

type tcase struct {
	fn   string
	args *pyjson.OrderedMap
	run  func() any
}

func genFit(r *rand.Rand, enc *tokenizer.Encoding) tcase {
	in := FitInput{
		SourceQuery:         text(r, 0, 12),
		CurrentDocumentJSON: longText(r),
		FactsBlock:          longText(r),
		BudgetHint:          pick(r, []string{"", fill(outputBudget, "max_output_tokens", "1200"), text(r, 0, 30)}),
		TaskFooter:          pick(r, []string{deltaTask, retractionTask, text(r, 0, 40)}),
		MaxInputTokens:      maxInput(r),
	}
	if r.IntN(2) == 0 {
		in.CandidateMarkdown = longText(r)
	}
	args := om("source_query", in.SourceQuery, "current_document_json", in.CurrentDocumentJSON,
		"candidate_markdown", in.CandidateMarkdown, "facts_block", in.FactsBlock, "budget_hint", in.BudgetHint,
		"task_footer", in.TaskFooter, "max_input_tokens", int64(in.MaxInputTokens))
	return tcase{"deltap.fit_parts", args, func() any {
		f := FitParts(enc, in)
		if f.Truncated {
			stats["truncated"]++
		}
		return om("document_json", f.DocumentJSON, "candidate", f.Candidate, "facts", f.Facts, "truncated", f.Truncated)
	}}
}

func genDelta(r *rand.Rand, enc *tokenizer.Encoding) tcase {
	rawFacts, fs := genFacts(r)
	var maxIn any
	if r.IntN(2) == 0 {
		maxIn = int64(maxInput(r))
	}
	p := DeltaPrompt{
		CurrentDocumentJSON: longText(r),
		SupportingFacts:     fs,
		SourceQuery:         text(r, 0, 12),
		MaxOutputTokens:     ptr(optInt(r)),
		MaxInputTokens:      ptr(maxIn),
		DocumentTokens:      ptr(optInt(r)),
		DocumentBudget:      ptr(optInt(r)),
	}
	zone := pick(r, zones)
	if zone != "" {
		p.TZ = must(time.LoadLocation(zone))
	}
	args := om("current_document_json", p.CurrentDocumentJSON, "supporting_facts", rawFacts, "source_query", p.SourceQuery,
		"max_output_tokens", ival(p.MaxOutputTokens), "max_input_tokens", maxIn, "document_tokens", ival(p.DocumentTokens),
		"document_budget", ival(p.DocumentBudget), "tz", zone)
	return tcase{"deltap.structured_delta_prompt", args, func() any { return count(StructuredDeltaPrompt(enc, p)) }}
}

func genRetraction(r *rand.Rand, enc *tokenizer.Encoding) tcase {
	rawR, retracted := genFacts(r)
	rawS, surviving := genFacts(r)
	var maxIn any
	if r.IntN(2) == 0 {
		maxIn = int64(maxInput(r))
	}
	p := RetractionPrompt{
		CurrentDocumentJSON: longText(r),
		RetractedFacts:      retracted,
		SurvivingFacts:      surviving,
		SourceQuery:         text(r, 0, 12),
		MaxOutputTokens:     ptr(optInt(r)),
		MaxInputTokens:      ptr(maxIn),
	}
	args := om("current_document_json", p.CurrentDocumentJSON, "retracted_facts", rawR, "surviving_facts", rawS,
		"source_query", p.SourceQuery, "max_output_tokens", ival(p.MaxOutputTokens), "max_input_tokens", maxIn)
	return tcase{"deltap.structured_retraction_prompt", args, func() any { return count(StructuredRetractionPrompt(enc, p)) }}
}

func ival(p *int) any {
	if p == nil {
		return nil
	}
	return int64(*p)
}

var stats = map[string]int{}

func count(prompt string) string {
	for marker, branch := range map[string]string{"## Document budget (EXCEEDED)\n": "exceeded", "## Document budget\n": "near",
		"## Output budget\n": "output", "truncated to fit the model": "truncated"} {
		if strings.Contains(prompt, marker) {
			stats[branch]++
		}
	}
	return prompt
}

type rawArgs struct{ m *pyjson.OrderedMap }

func (a rawArgs) MarshalJSON() ([]byte, error) { return []byte(dumps(a.m)), nil }

func dumps(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

func run(t *testing.T, gen func(r *rand.Rand) tcase) {
	r, n := oracletest.Rand(t), oracletest.N()
	clear(stats)
	mismatches := 0
	// Blocks bound the memory of a large N: every case holds whole prompts.
	for start := 0; start < n; start += 10000 {
		cases := make([]tcase, min(10000, n-start))
		calls := make([]oracle.BatchCall, len(cases))
		for i := range cases {
			cases[i] = gen(r)
			calls[i] = oracle.BatchCall{Fn: cases[i].fn, Args: rawArgs{cases[i].args}}
		}
		res, err := pool.CallMany(context.Background(), calls, 100)
		if err != nil {
			t.Fatal(err)
		}
		for i, py := range res {
			if py.Err != nil {
				t.Fatalf("case %d: %v", start+i, py.Err)
			}
			want := dumps(must(pyjson.Loads(py.Raw)))
			got := dumps(cases[i].run())
			if want != got {
				mismatches++
				if mismatches <= 5 {
					t.Errorf("case %d %s\nargs   %.1500s\n%s", start+i, cases[i].fn, dumps(cases[i].args), firstDiff([]byte(want), []byte(got)))
				}
			}
		}
	}
	b, _ := json.Marshal(stats)
	t.Logf("%d cases, %d mismatches (go stats %s)", n, mismatches, b)
}

func TestOracle(t *testing.T) {
	pool = oracletest.Pool(t, oracle.Options{})
	enc := encoding(t)
	t.Run("Fit", func(t *testing.T) {
		run(t, func(r *rand.Rand) tcase { return genFit(r, enc) })
		if stats["truncated"] == 0 && oracletest.N() >= 100 {
			t.Error("no case was truncated")
		}
	})
	t.Run("DeltaPrompt", func(t *testing.T) { run(t, func(r *rand.Rand) tcase { return genDelta(r, enc) }) })
	t.Run("RetractionPrompt", func(t *testing.T) { run(t, func(r *rand.Rand) tcase { return genRetraction(r, enc) }) })
}

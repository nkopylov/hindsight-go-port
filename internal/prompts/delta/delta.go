// Package delta builds the user prompts of a structured-delta mental-model refresh and of its
// retraction pass, fitted to the input-token budget (09 §2.4).
package delta

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/prompts"
)

var (
	StructuredDeltaSystemPrompt      = prompts.Text("delta/structured_delta_system")
	StructuredRetractionSystemPrompt = prompts.Text("delta/structured_retraction_system")

	fitFixed               = prompts.Text("delta/fit_current_document")
	outputBudget           = prompts.Text("delta/output_budget")
	documentBudgetExceeded = prompts.Text("delta/document_budget_exceeded")
	documentBudget         = prompts.Text("delta/document_budget")
	deltaTask              = prompts.Text("delta/task")
	deltaHead              = prompts.Text("delta/prompt_head")
	retractionOutputBudget = prompts.Text("delta/retraction_output_budget")
	retractionTask         = prompts.Text("delta/retraction_task")
	retractionHead         = prompts.Text("delta/retraction_head")
)

const (
	DefaultMaxInputTokens = 24_000

	factsHeader = "## SUPPORTING FACTS (recorded since last refresh — integrate what the document does not already say)\n"

	deltaTruncationNote = "\n\n*Note: Document or facts were truncated to fit the model " +
		"context window. Prefer minimal, high-leverage operations.*"
	retractionTruncationNote = "\n\n*Note: Document or fact lists were truncated to fit the model context " +
		"window. Prefer minimal, high-leverage operations, and keep anything you " +
		"cannot confidently attribute to a retracted fact.*"
)

// fill substitutes the {slot} fields of an f-string fragment in one pass.
func fill(tmpl string, kv ...string) string {
	pairs := []string{"{{", "{", "}}", "}"}
	for i := 0; i < len(kv); i += 2 {
		pairs = append(pairs, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(tmpl)
}

// FitInput holds the slots of the budget fitter. The refresh prompt leaves CandidateMarkdown empty;
// the retraction prompt puts the still-supported facts there and the retracted ones in FactsBlock.
type FitInput struct {
	SourceQuery         string
	CurrentDocumentJSON string
	CandidateMarkdown   string
	FactsBlock          string
	BudgetHint          string
	TaskFooter          string
	MaxInputTokens      int
}

// Fitted is the three oversized sections after fitting, and whether any of them was cut.
type Fitted struct {
	DocumentJSON string
	Candidate    string
	Facts        string
	Truncated    bool
}

func truncate(enc *tokenizer.Encoding, text string, maxTokens int) string {
	if maxTokens <= 0 {
		return ""
	}
	return enc.Truncate(text, maxTokens).Text
}

// FitParts shrinks the document, candidate and facts sections to fit MaxInputTokens.
func FitParts(enc *tokenizer.Encoding, in FitInput) Fitted {
	fixed := enc.Count(fill(fitFixed, "source_query", in.SourceQuery, "budget_hint", in.BudgetHint, "task_footer", in.TaskFooter))
	factsPrefix := enc.Count(factsHeader)
	reserved := min(4096, max(512, pyFloorDiv(in.MaxInputTokens, 8)))
	docShare := 85
	if in.CandidateMarkdown != "" {
		docShare = 55
	}
	docBudget := max(1024, pyFloorDiv((in.MaxInputTokens-fixed-reserved)*docShare, 100))
	candBudget := max(512, pyFloorDiv((in.MaxInputTokens-fixed-reserved)*30, 100))
	docJSON := truncate(enc, in.CurrentDocumentJSON, docBudget)
	candidate := truncate(enc, in.CandidateMarkdown, candBudget)
	unused := in.MaxInputTokens - fixed - enc.Count(docJSON) - enc.Count(candidate)
	factsBudget := max(256, max(reserved, unused)-factsPrefix)
	facts := truncate(enc, in.FactsBlock, factsBudget)
	return Fitted{
		DocumentJSON: docJSON,
		Candidate:    candidate,
		Facts:        facts,
		Truncated:    docJSON != in.CurrentDocumentJSON || candidate != in.CandidateMarkdown || facts != in.FactsBlock,
	}
}

func pyFloorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// Fact is one fact line of a prompt. ID and Type are the str() of the reference's values, "" when
// the key is absent. The dates are the raw values of occurred_start, occurred_end and mentioned_at,
// nil when absent.
type Fact struct {
	ID   string
	Type string
	Text string

	OccurredStart, OccurredEnd, MentionedAt any
}

func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

// shortDate is a date as a model reads it: the day in tz, plus HH:MM unless the time is a day's
// edge; a value fromisoformat rejects comes back as its str(). ok is false for a falsy value.
func shortDate(v any, tz *time.Location) (string, bool) {
	if !pyval.Truthy(v) {
		return "", false
	}
	d, err := pyiso.FromISOFormat(pyStr(v))
	if err != nil {
		return pyStr(v), true
	}
	y, mo, day, h, mi := d.Year, d.Month, d.Day, d.Hour, d.Minute
	if d.Aware {
		t := d.Time().In(tz)
		y, mo, day, h, mi = t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute()
	}
	date := fmt.Sprintf("%04d-%02d-%02d", y, mo, day)
	if (h == 0 && mi == 0) || (h == 23 && mi == 59) {
		return date, true
	}
	return fmt.Sprintf("%s %02d:%02d", date, h, mi), true
}

// FactDates is a fact's dates as a model reads them, e.g. "occurred 2025-06-01; mentioned
// 2025-06-03", or "". A nil tz is UTC.
func FactDates(f Fact, tz *time.Location) string {
	if tz == nil {
		tz = time.UTC
	}
	start, hasStart := shortDate(f.OccurredStart, tz)
	end, hasEnd := shortDate(f.OccurredEnd, tz)
	said, hasSaid := shortDate(f.MentionedAt, tz)
	var dates []string
	if hasStart {
		occurred := "occurred " + start
		if hasEnd && end != start {
			occurred += " to " + end
		}
		dates = append(dates, occurred)
	}
	if hasSaid {
		dates = append(dates, "mentioned "+said)
	}
	return strings.Join(dates, "; ")
}

func factText(f Fact) string {
	return strings.ReplaceAll(pyfmt.Strip(f.Text), "\n", " ")
}

// DeltaPrompt holds the arguments of the delta refresh user prompt; a nil pointer is Python's None.
type DeltaPrompt struct {
	CurrentDocumentJSON string
	SupportingFacts     []Fact
	SourceQuery         string
	MaxOutputTokens     *int
	MaxInputTokens      *int
	DocumentTokens      *int
	DocumentBudget      *int
	// TZ is the zone fact dates are shown in; nil is UTC.
	TZ *time.Location
}

// StructuredDeltaPrompt renders M.DELTA_USER.
func StructuredDeltaPrompt(enc *tokenizer.Encoding, p DeltaPrompt) string {
	lines := make([]string, 0, len(p.SupportingFacts))
	for _, f := range p.SupportingFacts {
		line := "- [" + f.Type + ":" + f.ID + "] "
		if dates := FactDates(f, p.TZ); dates != "" {
			line += "(" + dates + ") "
		}
		lines = append(lines, line+factText(f))
	}
	factsBlock := "(no supporting facts retrieved)"
	if len(lines) > 0 {
		factsBlock = strings.Join(lines, "\n")
	}

	budgetHint := ""
	if p.MaxOutputTokens != nil {
		budgetHint = fill(outputBudget, "max_output_tokens", strconv.Itoa(*p.MaxOutputTokens))
	}

	documentHint := ""
	if p.DocumentBudget != nil && p.DocumentTokens != nil {
		tokens, budget := *p.DocumentTokens, *p.DocumentBudget
		slots := []string{"document_tokens", strconv.Itoa(tokens), "document_budget", strconv.Itoa(budget)}
		switch {
		case tokens >= budget:
			documentHint = fill(documentBudgetExceeded, slots...)
		case tokens >= int(float64(budget)*0.8):
			documentHint = fill(documentBudget, slots...)
		}
	}

	fitted := FitParts(enc, FitInput{
		SourceQuery:         p.SourceQuery,
		CurrentDocumentJSON: p.CurrentDocumentJSON,
		FactsBlock:          factsBlock,
		BudgetHint:          budgetHint,
		TaskFooter:          deltaTask,
		MaxInputTokens:      inputCap(p.MaxInputTokens),
	})
	note := ""
	if fitted.Truncated {
		note = deltaTruncationNote
	}
	return fill(deltaHead,
		"source_query", p.SourceQuery,
		"fitted.document_json", fitted.DocumentJSON,
		"fitted.facts", fitted.Facts,
		"document_hint", documentHint,
		"budget_hint", budgetHint,
		"truncation_note", note,
		"task_footer", deltaTask,
	)
}

// RetractionPrompt holds the arguments of the retraction user prompt; a nil pointer is Python's None.
type RetractionPrompt struct {
	CurrentDocumentJSON string
	RetractedFacts      []Fact
	SurvivingFacts      []Fact
	SourceQuery         string
	MaxOutputTokens     *int
	MaxInputTokens      *int
}

func retractionLines(facts []Fact, empty string) string {
	lines := make([]string, 0, len(facts))
	for _, f := range facts {
		lines = append(lines, "- ["+f.Type+"] "+factText(f))
	}
	if s := strings.Join(lines, "\n"); s != "" {
		return s
	}
	return empty
}

// StructuredRetractionPrompt renders M.RETRACT_USER.
func StructuredRetractionPrompt(enc *tokenizer.Encoding, p RetractionPrompt) string {
	retracted := retractionLines(p.RetractedFacts, "(none)")
	surviving := retractionLines(p.SurvivingFacts, "(none listed)")

	budgetHint := ""
	if p.MaxOutputTokens != nil {
		budgetHint = fill(retractionOutputBudget, "max_output_tokens", strconv.Itoa(*p.MaxOutputTokens))
	}

	fitted := FitParts(enc, FitInput{
		SourceQuery:         p.SourceQuery,
		CurrentDocumentJSON: p.CurrentDocumentJSON,
		CandidateMarkdown:   surviving,
		FactsBlock:          retracted,
		BudgetHint:          budgetHint,
		TaskFooter:          retractionTask,
		MaxInputTokens:      inputCap(p.MaxInputTokens),
	})
	note := ""
	if fitted.Truncated {
		note = retractionTruncationNote
	}
	return fill(retractionHead,
		"source_query", p.SourceQuery,
		"fitted.document_json", fitted.DocumentJSON,
		"fitted.candidate", fitted.Candidate,
		"fitted.facts", fitted.Facts,
		"budget_hint", budgetHint,
		"truncation_note", note,
		"task_footer", retractionTask,
	)
}

func inputCap(v *int) int {
	if v == nil {
		return DefaultMaxInputTokens
	}
	return *v
}

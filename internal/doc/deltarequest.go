package doc

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const (
	correctionOpening = "That reply could not be used. Every operation is validated against the schema, and the whole " +
		"reply is refused when any one of them fails — so nothing you sent has been applied."
	correctionClosing = "Send the COMPLETE list again — every operation you still intend, including the ones that were " +
		"fine — as a single JSON object with one key, ``operations``. Each operation carries exactly the keys its shape " +
		"lists and no others: no key you invented, no key borrowed from a different operation, no key set to null to " +
		"stand in for one it does not take. Emit no prose outside the JSON object."
	unreachableSomeOpening = "Some operations in that reply refer to a section or block that is not in the document, so " +
		"they would be dropped while the rest are applied."
	unreachableAllOpening = "That reply could not be used: every operation refers to a section or block that is not in " +
		"the document, so nothing you sent has been applied."
	unreachableAddSection = "A section this reply adds has no id yet: to place a new section after it, set " +
		"``after_section_id`` to its heading exactly as you wrote it."
	unreachableClosing = "Send the COMPLETE list again, with every section_id and block_id copied exactly from the " +
		"document above, as a single JSON object with one key, ``operations``. Emit no prose outside the JSON object."
)

func dumpsQuoted(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{DefaultStr: true})
	if err != nil {
		panic(err)
	}
	return pyfmt.Slice(s, 0, 600)
}

// CorrectionPrompt is the follow-up turn for a refused reply: each rejected operation with its
// errors and what was sent, or the error text when nothing was rejected op by op.
func CorrectionPrompt(err error, rejected []RejectedOperation) string {
	lines := []string{correctionOpening, ""}
	if len(rejected) > 0 {
		lines = append(lines, "What failed:")
		for _, r := range rejected {
			lines = append(lines, "- operation at index "+strconv.Itoa(r.Index)+": "+r.Error, "  you sent: "+dumpsQuoted(r.Op))
		}
	} else {
		lines = append(lines, "What failed: "+excStr(err))
	}
	lines = append(lines, "", correctionClosing)
	return strings.Join(lines, "\n")
}

// excStr is the exception message of err without its class.
func excStr(err error) string {
	var je *pyjson.Error
	if errors.As(err, &je) {
		return je.Msg
	}
	return err.Error()
}

// IsBadReference reports whether a skip entry was caused by an id the document lacks.
func IsBadReference(entry *pyjson.OrderedMap) bool {
	reason := ""
	if v, ok := entry.Get("reason"); ok {
		reason = pyStr(v)
	}
	return strings.HasPrefix(reason, "unknown ") || strings.Contains(reason, " belongs to section ")
}

// UnreachableCorrectionPrompt is the follow-up turn when operations name sections or blocks the
// document does not have: the failed references, the real sections, and the blocks of every
// section a failed block operation named.
func UnreachableCorrectionPrompt(skipped []*pyjson.OrderedMap, d Document, anyApplied bool) string {
	opening := unreachableAllOpening
	if anyApplied {
		opening = unreachableSomeOpening
	}
	lines := []string{opening, "", "What failed:"}
	for _, e := range skipped {
		op := pyjson.NewOrderedMap()
		for k, v := range e.All() {
			if k != "reason" {
				op.Set(k, v)
			}
		}
		reason, _ := e.Get("reason")
		lines = append(lines, "- "+pyStr(reason)+"; you sent: "+dumpsQuoted(op))
	}
	lines = append(lines, "", "The document's sections are:")
	for _, s := range d.Sections {
		lines = append(lines, "- "+s.ID+": "+s.Heading)
	}
	seen := map[string]bool{}
	for _, e := range skipped {
		if b, _ := e.Get("block_id"); !pyval.Truthy(b) {
			continue
		}
		v, _ := e.Get("section_id")
		id, ok := v.(string)
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		s := d.SectionByID(id)
		if s == nil {
			continue
		}
		lines = append(lines, "", "The blocks of section "+s.ID+" are:")
		for _, b := range s.Blocks {
			lines = append(lines, "- "+b.ID+": "+pyval.Repr(pyfmt.Slice(b.Text, 0, 80)))
		}
	}
	for _, e := range skipped {
		if v, _ := e.Get("op"); v == OpAddSection {
			lines = append(lines, "", unreachableAddSection)
			break
		}
	}
	lines = append(lines, "", unreachableClosing)
	return strings.Join(lines, "\n")
}

// refusable reports whether err is one the ask-again path answers: a ValueError or TypeError,
// including JSON decode and unicode decode errors and refused operation lists.
func refusable(err error) bool {
	var de *pyjson.DecodeError
	var inv *OperationsInvalidError
	if errors.As(err, &de) || errors.As(err, &inv) {
		return true
	}
	class := ""
	var pe *pyval.Exception
	var je *pyjson.Error
	switch {
	case errors.As(err, &pe):
		class = pe.Class
	case errors.As(err, &je):
		class = je.Class
	}
	switch class {
	case "ValueError", "TypeError", "JSONDecodeError", "UnicodeDecodeError":
		return true
	}
	return false
}

// firstReplyVerdict decides on the first reply: the accepted list, or the correction turn to ask
// with. With d set, a reply whose operations cannot all land is refused too: every skip when none
// applied, else only the bad references.
func firstReplyVerdict(content any, d *Document) (*OperationList, string, error) {
	list, err := ParseDeltaOperationList(content)
	if err != nil {
		if !refusable(err) {
			return nil, "", err
		}
		var inv *OperationsInvalidError
		var rejected []RejectedOperation
		if errors.As(err, &inv) {
			rejected = inv.Rejected
		}
		return nil, CorrectionPrompt(err, rejected), nil
	}
	if d == nil || len(list.Operations) == 0 {
		return list, "", nil
	}
	outcome := ApplyOperations(*d, list.Operations)
	unreachable := outcome.Skipped
	if outcome.Changed() {
		unreachable = nil
		for _, e := range outcome.Skipped {
			if IsBadReference(e) {
				unreachable = append(unreachable, e)
			}
		}
	}
	if len(unreachable) == 0 {
		return list, "", nil
	}
	return nil, UnreachableCorrectionPrompt(unreachable, *d, outcome.Changed()), nil
}

// Caller is the LLM a delta request runs on.
type Caller interface {
	Call(ctx context.Context, r llm.Request) (llm.Result, error)
}

// DeltaRequest is one delta-shaped call. Document, when set, also refuses a reply whose
// operations name sections or blocks the document lacks (the edit pass; the retraction pass
// leaves it nil).
type DeltaRequest struct {
	SystemPrompt        string
	UserPrompt          string
	Scope               string
	Document            *Document
	StrictSchema        bool
	MaxCompletionTokens *int
	Temperature         *float64
}

func callResampling(ctx context.Context, c Caller, r llm.Request) (llm.Result, error) {
	res, err := c.Call(ctx, r)
	var tooLong *llm.OutputTooLongError
	if errors.As(err, &tooLong) {
		return c.Call(ctx, r)
	}
	return res, err
}

// RequestDeltaOperations asks for an operation list with the operation schema attached, and
// asks once more, appending the refused reply and a correction turn, when the reply is refused.
// A reply that runs to the output cap is sampled once more on either ask.
func RequestDeltaOperations(ctx context.Context, c Caller, r DeltaRequest) (*OperationList, error) {
	strict := r.StrictSchema
	req := llm.Request{
		Messages:            []llm.Message{{Role: "system", Content: r.SystemPrompt}, {Role: "user", Content: r.UserPrompt}},
		ResponseFormat:      jsonschema.DeltaOperations(),
		StrictSchema:        &strict,
		SkipValidation:      true,
		Scope:               r.Scope,
		MaxCompletionTokens: r.MaxCompletionTokens,
		Temperature:         r.Temperature,
		AcceptReply: func(reply llm.Result) bool {
			_, correction, err := firstReplyVerdict(reply.Content, r.Document)
			return err == nil && correction == ""
		},
	}
	first, err := callResampling(ctx, c, req)
	if err != nil {
		return nil, err
	}
	list, correction, err := firstReplyVerdict(first.Content, r.Document)
	if err != nil || correction == "" {
		return list, err
	}
	retry := req
	if retry.Messages, err = llm.ReaskMessages(req.Messages, first.Content, correction); err != nil {
		return nil, err
	}
	second, err := callResampling(ctx, c, retry)
	if err != nil {
		return nil, err
	}
	return ParseDeltaOperationList(second.Content)
}

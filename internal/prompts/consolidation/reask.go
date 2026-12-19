package consolidation

import (
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// ResponseModelTitle is the class name pydantic reports for the per-batch response model.
const ResponseModelTitle = "_Constrained"

const deleteModelTitle = "_DeleteAction"

// maxReaskErrors is how many validation errors the re-ask lists.
const maxReaskErrors = 10

// TypeError is the TypeError a text validator raises on a non-string value that is truthy. It is
// not a validation error: it escapes the item filter and the re-ask.
type TypeError struct{ Msg string }

func (e *TypeError) Error() string   { return e.Msg }
func (e *TypeError) PyClass() string { return "TypeError" }

func sanitizeValue(v any) (string, error) {
	if !pyval.Truthy(v) {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", &TypeError{Msg: fmt.Sprintf("expected string or bytes-like object, got '%s'", pyval.TypeName(v))}
	}
	return llm.SanitizeText(s), nil
}

type validator struct {
	errs []pyerrors.LineError
}

func (v *validator) fail(loc []any, typ string, input any) {
	v.errs = append(v.errs, pyerrors.LineError{Loc: loc, Type: typ, Msg: pydanticMessage(typ), Input: replInput(input)})
}

func (v *validator) modelType(loc []any, title string, input any) {
	v.errs = append(v.errs, pyerrors.LineError{Loc: loc, Type: "model_type",
		Msg: "Input should be a valid dictionary or instance of " + title, Input: replInput(input)})
}

func at(loc []any, more ...any) []any { return append(append([]any{}, loc...), more...) }

// str validates an optional str field with default "".
func (v *validator) str(m *pyjson.OrderedMap, key string, loc []any) string {
	x, ok := m.Get(key)
	if !ok {
		return ""
	}
	s, ok := x.(string)
	if !ok {
		v.fail(at(loc, key), "string_type", x)
	}
	return s
}

// ValidateReply validates a decoded reply against the batch response model as pydantic does in
// lax mode: invalid fact entries and invalid observation changes are dropped one by one, texts
// are sanitized. It returns *pyerrors.ValidationError when the reply's shape is wrong, or
// *TypeError when a text field holds a non-string.
func ValidateReply(reply any) (*core.FactBatchResponse, error) {
	m, ok := reply.(*pyjson.OrderedMap)
	if !ok {
		v := &validator{}
		v.modelType(nil, ResponseModelTitle, reply)
		return nil, &pyerrors.ValidationError{Title: ResponseModelTitle, Errors: v.errs}
	}
	v := &validator{}
	out := &core.FactBatchResponse{Facts: []core.FactDecision{}, Deletes: []core.DeleteAction{}}
	if x, ok := m.Get("facts"); ok {
		items, isList := x.([]any)
		if !isList {
			v.fail([]any{"facts"}, "list_type", x)
		}
		for _, item := range items {
			f, keep, err := validateFact(item)
			if err != nil {
				return nil, err
			}
			if keep {
				out.Facts = append(out.Facts, f)
			}
		}
	}
	if x, ok := m.Get("deletes"); ok {
		items, isList := x.([]any)
		if !isList {
			v.fail([]any{"deletes"}, "list_type", x)
		}
		for i, item := range items {
			if d, ok := v.delete(item, []any{"deletes", int64(i)}); ok {
				out.Deletes = append(out.Deletes, d)
			}
		}
	}
	if len(v.errs) > 0 {
		return nil, &pyerrors.ValidationError{Title: ResponseModelTitle, Errors: v.errs}
	}
	return out, nil
}

func validateFact(item any) (core.FactDecision, bool, error) {
	f := core.FactDecision{Existing: []core.ObservationChange{}, New: []string{}}
	m, ok := item.(*pyjson.OrderedMap)
	if !ok {
		return f, false, nil
	}
	v := &validator{}
	f.FactID = v.str(m, "fact_id", nil)
	f.About = v.str(m, "about", nil)
	f.Kind = v.str(m, "kind", nil)
	if x, ok := m.Get("existing"); ok {
		items, isList := x.([]any)
		if !isList {
			v.fail([]any{"existing"}, "list_type", x)
		}
		f.Existing = []core.ObservationChange{}
		for _, it := range items {
			c, keep, err := validateChange(it)
			if err != nil {
				return f, false, err
			}
			if keep {
				f.Existing = append(f.Existing, c)
			}
		}
	}
	f.Adds = v.str(m, "adds", nil)
	if x, ok := m.Get("new"); ok {
		items, isList := x.([]any)
		if !isList {
			v.fail([]any{"new"}, "list_type", x)
		}
		f.New = []string{}
		for _, it := range items {
			t, err := sanitizeValue(it)
			if err != nil {
				return f, false, err
			}
			if pyfmt.Strip(t) != "" {
				f.New = append(f.New, t)
			}
		}
	}
	if x, ok := m.Get("same_as_fact"); ok && x != nil {
		if s, isStr := x.(string); isStr {
			f.SameAsFact = &s
		} else {
			v.fail([]any{"same_as_fact"}, "string_type", x)
		}
	}
	return f, len(v.errs) == 0, nil
}

func validateChange(item any) (core.ObservationChange, bool, error) {
	var c core.ObservationChange
	m, ok := item.(*pyjson.OrderedMap)
	if !ok {
		return c, false, nil
	}
	v := &validator{}
	if x, ok := m.Get("observation_id"); !ok {
		v.fail([]any{"observation_id"}, "missing", m)
	} else if s, isStr := x.(string); isStr {
		c.ObservationID = s
	} else {
		v.fail([]any{"observation_id"}, "string_type", x)
	}
	c.ObservationAbout = v.str(m, "observation_about", nil)
	c.Effect = v.str(m, "effect", nil)
	c.ObservationText = v.str(m, "observation_text", nil)
	if x, ok := m.Get("text"); ok {
		t, err := sanitizeValue(x)
		if err != nil {
			return c, false, err
		}
		c.Text = t
	}
	return c, len(v.errs) == 0, nil
}

func (v *validator) delete(item any, loc []any) (core.DeleteAction, bool) {
	var d core.DeleteAction
	m, ok := item.(*pyjson.OrderedMap)
	if !ok {
		v.modelType(loc, deleteModelTitle, item)
		return d, false
	}
	before := len(v.errs)
	key := "observation_id"
	x, ok := m.Get(key)
	if !ok {
		key = "id"
		x, ok = m.Get(key)
	}
	switch s, isStr := x.(string); {
	case !ok:
		v.fail(at(loc, "observation_id"), "missing", m)
	case isStr:
		d.ObservationID = s
	default:
		v.fail(at(loc, key), "string_type", x)
	}
	if x, ok := m.Get("merged_into"); ok && x != nil {
		if s, isStr := x.(string); isStr {
			d.MergedInto = &s
		} else {
			v.fail(at(loc, "merged_into"), "string_type", x)
		}
	}
	d.Reason = v.str(m, "reason", loc)
	return d, len(v.errs) == before
}

// Why a reply was discarded, as the re-ask names it.
const (
	WhySchema     = "it did not match the schema"
	WhyIncomplete = "it left out text it must write"
)

// SchemaErrorLines lists the first errors of a refused reply, one "- loc: msg" line each.
func SchemaErrorLines(e *pyerrors.ValidationError) string {
	errs := e.Errors[:min(len(e.Errors), maxReaskErrors)]
	lines := make([]string, len(errs))
	for i, le := range errs {
		parts := make([]string, len(le.Loc))
		for k, p := range le.Loc {
			parts[k] = fmt.Sprint(p)
		}
		loc := strings.Join(parts, ".")
		if loc == "" {
			loc = "(top level)"
		}
		lines[i] = "- " + loc + ": " + le.Msg
	}
	return strings.Join(lines, "\n")
}

// ReaskCorrection is the re-ask turn saying why the reply was discarded and listing errors.
func ReaskCorrection(why, errors string) (string, error) {
	return pyfmt.Format(reaskTemplate, nil, map[string]any{"why": why, "errors": errors})
}

// ReaskMessages is the batch request plus the refused reply and the correction listing its
// validation errors.
func ReaskMessages(messages []llm.Message, reply any, e *pyerrors.ValidationError) ([]llm.Message, error) {
	correction, err := ReaskCorrection(WhySchema, SchemaErrorLines(e))
	if err != nil {
		return nil, err
	}
	return llm.ReaskMessages(messages, reply, correction)
}

// replInput is a decoded JSON value in the form pyfmt.Repr takes.
func replInput(v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		d := make(pyfmt.Dict, 0, x.Len())
		for k, e := range x.All() {
			d = append(d, pyfmt.Item{Key: k, Value: replInput(e)})
		}
		return d
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = replInput(e)
		}
		return out
	}
	return v
}

package binding

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// ErrorDetail is one entry of a 422 detail list: pydantic's error dict without url, as FastAPI
// renders it (loc already carries the location prefix).
type ErrorDetail struct {
	Type  string
	Loc   []any // string or int
	Msg   string
	Input any
	// Ctx keys in pydantic's order; nil when the error type has no context.
	Ctx *pyjson.OrderedMap
}

// ValidationError is a failed binding: the response is 422 with every error.
type ValidationError struct {
	Errors []ErrorDetail
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%d validation errors", len(e.Errors))
}

// Detail is the JSON value of the response's "detail" key.
func (e *ValidationError) Detail() []any {
	out := make([]any, len(e.Errors))
	for i, d := range e.Errors {
		m := pyjson.NewOrderedMap()
		m.Set("type", d.Type)
		m.Set("loc", d.Loc)
		m.Set("msg", d.Msg)
		m.Set("input", jsonableInput(d.Input))
		if d.Ctx != nil {
			m.Set("ctx", d.Ctx)
		}
		out[i] = m
	}
	return out
}

// encodable is false for what json.dumps(allow_nan=False) or the UTF-8 encoder refuses: a
// non-finite float or a lone surrogate in an echoed input.
func encodable(v any) bool {
	switch x := v.(type) {
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0)
	case string:
		return utf8.ValidString(x)
	case []any:
		for _, e := range x {
			if !encodable(e) {
				return false
			}
		}
	case *pyjson.OrderedMap:
		for k, e := range x.All() {
			if !encodable(k) || !encodable(e) {
				return false
			}
		}
	}
	return true
}

// jsonableInput is the JSON form of an error's input: raw bytes become text, models their field
// dict, uploads an empty dict.
func jsonableInput(v any) any {
	switch x := v.(type) {
	case []byte:
		return string(x)
	case *Model:
		return x.Dump()
	case *Upload:
		return pyjson.NewOrderedMap()
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = jsonableInput(e)
		}
		return out
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, jsonableInput(e))
		}
		return out
	}
	return v
}

func ctx(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i+1 < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func newErr(typ string, input any, c *pyjson.OrderedMap) ErrorDetail {
	return ErrorDetail{Type: typ, Msg: message(typ, c), Input: input, Ctx: c}
}

var messages = map[string]string{
	"missing":                    "Field required",
	"string_type":                "Input should be a valid string",
	"string_unicode":             "Input should be a valid string, unable to parse raw data as a unicode string",
	"string_too_short":           "String should have at least {min_length} character{expected_plural}",
	"string_too_long":            "String should have at most {max_length} character{expected_plural}",
	"int_type":                   "Input should be a valid integer",
	"int_parsing":                "Input should be a valid integer, unable to parse string as an integer",
	"int_parsing_size":           "Unable to parse input string as an integer, exceeded maximum size",
	"int_from_float":             "Input should be a valid integer, got a number with a fractional part",
	"finite_number":              "Input should be a finite number",
	"float_type":                 "Input should be a valid number",
	"float_parsing":              "Input should be a valid number, unable to parse string as a number",
	"bool_type":                  "Input should be a valid boolean",
	"bool_parsing":               "Input should be a valid boolean, unable to interpret input",
	"greater_than":               "Input should be greater than {gt}",
	"greater_than_equal":         "Input should be greater than or equal to {ge}",
	"less_than":                  "Input should be less than {lt}",
	"less_than_equal":            "Input should be less than or equal to {le}",
	"list_type":                  "Input should be a valid list",
	"dict_type":                  "Input should be a valid dictionary",
	"too_short":                  "{field_type} should have at least {min_length} item{expected_plural} after validation, not {actual_length}",
	"too_long":                   "{field_type} should have at most {max_length} item{expected_plural} after validation, not {actual_length}",
	"model_type":                 "Input should be a valid dictionary or instance of {class_name}",
	"model_attributes_type":      "Input should be a valid dictionary or object to extract fields from",
	"literal_error":              "Input should be {expected}",
	"enum":                       "Input should be {expected}",
	"extra_forbidden":            "Extra inputs are not permitted",
	"value_error":                "Value error, {error}",
	"datetime_type":              "Input should be a valid datetime",
	"datetime_parsing":           "Input should be a valid datetime, {error}",
	"datetime_from_date_parsing": "Input should be a valid datetime or date, {error}",
	"none_required":              "Input should be None",
	"union_tag_invalid":          "Input tag '{tag}' found using {discriminator} does not match any of the expected tags: {expected_tags}",
	"union_tag_not_found":        "Unable to extract tag using discriminator {discriminator}",
}

// message renders pydantic's message template for the error type with its context.
func message(typ string, c *pyjson.OrderedMap) string {
	tmpl, ok := messages[typ]
	if !ok {
		return typ
	}
	if c == nil {
		return tmpl
	}
	for k, v := range c.All() {
		var s string
		switch x := v.(type) {
		case string:
			s = x
		case float64:
			s = pyfmt.FloatRepr(x)
		default:
			s = fmt.Sprint(x)
		}
		tmpl = strings.ReplaceAll(tmpl, "{"+k+"}", s)
	}
	if n, ok := c.Get("min_length"); ok {
		tmpl = strings.ReplaceAll(tmpl, "{expected_plural}", plural(n))
	}
	if n, ok := c.Get("max_length"); ok {
		tmpl = strings.ReplaceAll(tmpl, "{expected_plural}", plural(n))
	}
	return tmpl
}

func plural(n any) string {
	if i, ok := n.(int64); ok && i == 1 {
		return ""
	}
	if i, ok := n.(int); ok && i == 1 {
		return ""
	}
	return "s"
}

// withLoc returns errs with prefix prepended to every loc.
func withLoc(errs []ErrorDetail, prefix ...any) []ErrorDetail {
	for i := range errs {
		errs[i].Loc = append(append([]any{}, prefix...), errs[i].Loc...)
	}
	return errs
}

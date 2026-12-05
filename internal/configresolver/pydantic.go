package configresolver

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// A small Pydantic v2 (python mode, lax) validator for the request models that bank config
// values are checked against, with Pydantic's error types, messages and str() rendering.

type pyErr struct {
	typ   string
	loc   []any
	msg   string
	input any
}

type validator interface {
	validate(v any, loc []any) (any, []pyErr)
}

func fail(typ, msg string, loc []any, input any) []pyErr {
	return []pyErr{{typ: typ, loc: loc, msg: msg, input: input}}
}

func at(loc []any, k any) []any { return append(append([]any(nil), loc...), k) }

type strV struct{}

func (strV) validate(v any, loc []any) (any, []pyErr) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	return nil, fail("string_type", "Input should be a valid string", loc, v)
}

type boolV struct{}

var boolStrings = map[string]bool{"0": false, "off": false, "f": false, "false": false, "n": false, "no": false,
	"1": true, "on": true, "t": true, "true": true, "y": true, "yes": true}

func (boolV) validate(v any, loc []any) (any, []pyErr) {
	const parsing = "Input should be a valid boolean, unable to interpret input"
	switch x := v.(type) {
	case bool:
		return x, nil
	case string:
		if b, ok := boolStrings[strings.ToLower(x)]; ok {
			return b, nil
		}
		return nil, fail("bool_parsing", parsing, loc, v)
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) || x != math.Trunc(x) {
			break
		}
		switch x {
		case 0:
			return false, nil
		case 1:
			return true, nil
		}
		return nil, fail("bool_parsing", parsing, loc, v)
	}
	if n, ok := pyval.BigInt(v); ok {
		switch {
		case n.Sign() == 0:
			return false, nil
		case n.IsInt64() && n.Int64() == 1:
			return true, nil
		}
		return nil, fail("bool_parsing", parsing, loc, v)
	}
	return nil, fail("bool_type", "Input should be a valid boolean", loc, v)
}

type intV struct{ ge *int64 }

var intString = regexp.MustCompile(`^[+-]?[0-9]+(?:_[0-9]+)*(?:\.0*)?$`)

func (iv intV) validate(v any, loc []any) (any, []pyErr) {
	var n *big.Int
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if !intString.MatchString(s) {
			return nil, fail("int_parsing", "Input should be a valid integer, unable to parse string as an integer", loc, v)
		}
		s, _, _ = strings.Cut(strings.ReplaceAll(s, "_", ""), ".")
		n, _ = new(big.Int).SetString(strings.TrimPrefix(s, "+"), 10)
	case float64:
		switch {
		case math.IsInf(x, 0) || math.IsNaN(x):
			return nil, fail("finite_number", "Input should be a finite number", loc, v)
		case x != math.Trunc(x):
			return nil, fail("int_from_float", "Input should be a valid integer, got a number with a fractional part", loc, v)
		case x >= 0x1p63 || x < -0x1p63:
			return nil, fail("int_parsing_size", "Unable to parse input string as an integer, exceeded maximum size", loc, v)
		}
		n = big.NewInt(int64(x))
	default:
		var ok bool
		if n, ok = pyval.BigInt(v); !ok {
			return nil, fail("int_type", "Input should be a valid integer", loc, v)
		}
	}
	if iv.ge != nil && n.Cmp(big.NewInt(*iv.ge)) < 0 {
		return nil, fail("greater_than_equal", fmt.Sprintf("Input should be greater than or equal to %d", *iv.ge), loc, v)
	}
	return n, nil
}

func ge(n int64) *int64 { return &n }

type literalV struct {
	values []string
	enum   bool
}

func (lv literalV) validate(v any, loc []any) (any, []pyErr) {
	if s, ok := v.(string); ok {
		for _, w := range lv.values {
			if s == w {
				return s, nil
			}
		}
	}
	typ := "literal_error"
	if lv.enum {
		typ = "enum"
	}
	return nil, fail(typ, "Input should be "+orList(lv.values), loc, v)
}

func orList(values []string) string {
	q := make([]string, len(values))
	for i, s := range values {
		q[i] = pyval.Repr(s)
	}
	if len(q) == 1 {
		return q[0]
	}
	return strings.Join(q[:len(q)-1], ", ") + " or " + q[len(q)-1]
}

type listV struct{ item validator }

func (lv listV) validate(v any, loc []any) (any, []pyErr) {
	l, ok := v.([]any)
	if !ok {
		return nil, fail("list_type", "Input should be a valid list", loc, v)
	}
	out := make([]any, len(l))
	var errs []pyErr
	for i, e := range l {
		r, es := lv.item.validate(e, at(loc, i))
		out[i], errs = r, append(errs, es...)
	}
	return out, errs
}

// dictV is dict[str, val]; a nil val accepts any values.
type dictV struct{ val validator }

func (dv dictV) validate(v any, loc []any) (any, []pyErr) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, fail("dict_type", "Input should be a valid dictionary", loc, v)
	}
	if dv.val == nil {
		return m, nil
	}
	var errs []pyErr
	for k, e := range m.All() {
		_, es := dv.val.validate(e, at(loc, k))
		errs = append(errs, es...)
	}
	return m, errs
}

type optional struct{ inner validator }

func (o optional) validate(v any, loc []any) (any, []pyErr) {
	if v == nil {
		return nil, nil
	}
	return o.inner.validate(v, loc)
}

type field struct {
	name     string
	alias    string // validation alias; the name is accepted too (populate_by_name)
	typ      validator
	required bool
	def      any
	after    func(v any) (any, error)
}

type modelV struct {
	name        string
	fields      []field
	extraForbid bool
	after       func(vals map[string]any) error
}

// modelVal is a validated model: its class name and field values.
type modelVal struct {
	name string
	vals map[string]any
}

func (mv *modelV) validate(v any, loc []any) (any, []pyErr) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, fail("model_type", "Input should be a valid dictionary or instance of "+mv.name, loc, v)
	}
	vals := map[string]any{}
	used := map[string]bool{}
	var errs []pyErr
	for _, f := range mv.fields {
		key := f.name
		if f.alias != "" {
			key = f.alias
		}
		raw, present := m.Get(key)
		if !present && f.alias != "" {
			if raw, present = m.Get(f.name); present {
				key = f.name
			}
		}
		if !present {
			if f.required {
				errs = append(errs, fail("missing", "Field required", at(loc, key), m)...)
			} else {
				vals[f.name] = f.def
			}
			continue
		}
		used[key] = true
		r, es := f.typ.validate(raw, at(loc, key))
		if len(es) == 0 && f.after != nil {
			var err error
			if r, err = f.after(r); err != nil {
				if exc, ok := err.(*pyval.Exception); ok && exc.Class != "ValueError" {
					panic(fatal{exc})
				}
				es = fail("value_error", "Value error, "+err.Error(), at(loc, key), raw)
			}
		}
		vals[f.name], errs = r, append(errs, es...)
	}
	if mv.extraForbid {
		for k, e := range m.All() {
			if !used[k] {
				errs = append(errs, fail("extra_forbidden", "Extra inputs are not permitted", at(loc, k), e)...)
			}
		}
	}
	if len(errs) == 0 && mv.after != nil {
		if err := mv.after(vals); err != nil {
			errs = fail("value_error", "Value error, "+err.Error(), loc, m)
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return modelVal{name: mv.name, vals: vals}, nil
}

// unionV is a left_to_right union of models: the first member that validates wins.
type unionV struct{ members []*modelV }

func (uv unionV) validate(v any, loc []any) (any, []pyErr) {
	var errs []pyErr
	for _, m := range uv.members {
		r, es := m.validate(v, at(loc, m.name))
		if len(es) == 0 {
			return r, nil
		}
		errs = append(errs, es...)
	}
	return nil, errs
}

func joinLoc(loc []any) string {
	parts := make([]string, len(loc))
	for i, p := range loc {
		switch x := p.(type) {
		case string:
			parts[i] = x
		case int:
			parts[i] = strconv.Itoa(x)
		}
	}
	return strings.Join(parts, ".")
}

// validationErrorString is str(ValidationError) for errors raised by model title.
func validationErrorString(title string, errs []pyErr) string {
	var b strings.Builder
	plural := "s"
	if len(errs) == 1 {
		plural = ""
	}
	fmt.Fprintf(&b, "%d validation error%s for %s", len(errs), plural, title)
	for _, e := range errs {
		b.WriteString("\n")
		if len(e.loc) > 0 {
			b.WriteString(joinLoc(e.loc) + "\n")
		}
		fmt.Fprintf(&b, "  %s [type=%s, input_value=%s, input_type=%s]\n", e.msg, e.typ, truncatedRepr(e.input), pyval.TypeName(e.input))
		fmt.Fprintf(&b, "    For further information visit https://errors.pydantic.dev/2.14/v/%s", e.typ)
	}
	return b.String()
}

func truncatedRepr(v any) string {
	r := pyval.Repr(v)
	if len(r) <= 50 {
		return r
	}
	head := 25
	for !utf8.RuneStart(r[head]) {
		head--
	}
	tail := len(r) - 24
	for tail < len(r) && !utf8.RuneStart(r[tail]) {
		tail++
	}
	return r[:head] + "..." + r[tail:]
}

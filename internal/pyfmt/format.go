package pyfmt

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// Error is a Python exception: Class is type(e).__name__ and Msg is str(e).
type Error struct {
	Class string
	Msg   string
}

func (e *Error) Error() string { return e.Class + ": " + e.Msg }

func pyErr(class, msg string) *Error { return &Error{Class: class, Msg: msg} }

func valueError(msg string) *Error { return pyErr("ValueError", msg) }

// Dict is a Python dict; iteration and repr follow insertion order.
type Dict []Item

// Item is one key/value pair of a Dict. Keys are strings, ints or bools.
type Item struct {
	Key   any
	Value any
}

// Namespace is a types.SimpleNamespace with its attributes in insertion order.
type Namespace []Attr

// Attr is one attribute of a Namespace.
type Attr struct {
	Name  string
	Value any
}

// Format is template.format(*args, **kwargs). Values are string, int, int64, *big.Int, float64,
// bool, nil, []any (list), Dict and Namespace. A Python exception comes back as *Error.
func Format(template string, args []any, kwargs map[string]any) (string, error) {
	f := formatter{args: args, kwargs: kwargs}
	var out strings.Builder
	if err := f.build([]rune(template), 2, &out); err != nil {
		return "", err
	}
	return out.String(), nil
}

const (
	autoInit = iota
	autoAuto
	autoManual
)

type formatter struct {
	args     []any
	kwargs   map[string]any
	auto     int
	autoNext int
}

func (f *formatter) build(s []rune, depth int, out *strings.Builder) error {
	if depth <= 0 {
		return valueError("Max string recursion exceeded")
	}
	pos := 0
	for pos < len(s) {
		start := pos
		var c rune
		markup := false
		for pos < len(s) {
			c = s[pos]
			pos++
			if c == '{' || c == '}' {
				markup = true
				break
			}
		}
		atEnd := pos >= len(s)
		n := pos - start
		if c == '}' && (atEnd || s[pos] != c) {
			return valueError("Single '}' encountered in format string")
		}
		if atEnd && c == '{' {
			return valueError("Single '{' encountered in format string")
		}
		if !atEnd {
			if s[pos] == c {
				pos++
				markup = false
			} else {
				n--
			}
		}
		out.WriteString(string(s[start : start+n]))
		if !markup {
			continue
		}
		fld, next, err := parseField(s, pos)
		if err != nil {
			return err
		}
		pos = next
		if err := f.output(fld, depth, out); err != nil {
			return err
		}
	}
	return nil
}

type field struct {
	name   []rune
	conv   rune
	spec   []rune
	expand bool
}

func parseField(s []rune, pos int) (field, int, error) {
	var fld field
	nameStart := pos
	var c rune
scan:
	for pos < len(s) {
		c = s[pos]
		pos++
		switch c {
		case '{':
			return fld, pos, valueError("unexpected '{' in field name")
		case '[':
			for pos < len(s) && s[pos] != ']' {
				pos++
			}
		case '}', ':', '!':
			break scan
		}
	}
	fld.name = s[nameStart : pos-1]
	if c != '!' && c != ':' {
		if c != '}' {
			return fld, pos, valueError("expected '}' before end of string")
		}
		return fld, pos, nil
	}
	if c == '!' {
		if pos >= len(s) {
			return fld, pos, valueError("end of string while looking for conversion specifier")
		}
		fld.conv = s[pos]
		pos++
		if pos < len(s) {
			c = s[pos]
			pos++
			if c == '}' {
				return fld, pos, nil
			}
			if c != ':' {
				return fld, pos, valueError("expected ':' after conversion specifier")
			}
		}
	}
	specStart := pos
	count := 1
	for pos < len(s) {
		c = s[pos]
		pos++
		switch c {
		case '{':
			fld.expand = true
			count++
		case '}':
			count--
			if count == 0 {
				fld.spec = s[specStart : pos-1]
				return fld, pos, nil
			}
		}
	}
	return fld, pos, valueError("unmatched '{' in format spec")
}

func (f *formatter) output(fld field, depth int, out *strings.Builder) error {
	obj, err := f.fieldValue(fld.name)
	if err != nil {
		return err
	}
	if fld.conv != 0 {
		if obj, err = convert(obj, fld.conv); err != nil {
			return err
		}
	}
	spec := fld.spec
	if fld.expand {
		var b strings.Builder
		if err := f.build(spec, depth-1, &b); err != nil {
			return err
		}
		spec = []rune(b.String())
	}
	s, err := formatValue(obj, spec)
	if err != nil {
		return err
	}
	out.WriteString(s)
	return nil
}

func convert(obj any, conv rune) (any, error) {
	switch conv {
	case 'r':
		return repr(obj)
	case 's':
		return str(obj)
	case 'a':
		r, err := repr(obj)
		if err != nil {
			return nil, err
		}
		return asciiEscape(r), nil
	}
	if conv > 32 && conv < 127 {
		return nil, valueError("Unknown conversion specifier " + string(conv))
	}
	return nil, valueError(fmt.Sprintf("Unknown conversion specifier \\x%x", conv))
}

func (f *formatter) fieldValue(name []rune) (any, error) {
	i := 0
	for i < len(name) && name[i] != '[' && name[i] != '.' {
		i++
	}
	first, rest := name[:i], name[i:]
	idx, err := fieldInteger(first)
	if err != nil {
		return nil, err
	}
	empty := len(first) == 0
	if empty || idx != -1 {
		if f.auto == autoInit {
			f.auto = autoManual
			if empty {
				f.auto = autoAuto
			}
		}
		if f.auto == autoManual && empty {
			return nil, valueError("cannot switch from manual field specification to automatic field numbering")
		}
		if f.auto == autoAuto && !empty {
			return nil, valueError("cannot switch from automatic field numbering to manual field specification")
		}
		if empty {
			idx = f.autoNext
			f.autoNext++
		}
	}
	var obj any
	if idx == -1 {
		key := string(first)
		v, ok := f.kwargs[key]
		if !ok {
			return nil, pyErr("KeyError", reprString(key))
		}
		obj = v
	} else {
		if idx >= len(f.args) {
			return nil, pyErr("IndexError", fmt.Sprintf("Replacement index %d out of range for positional args tuple", idx))
		}
		obj = f.args[idx]
	}
	pos := 0
	for pos < len(rest) {
		c := rest[pos]
		pos++
		switch c {
		case '.':
			start := pos
			for pos < len(rest) && rest[pos] != '[' && rest[pos] != '.' {
				pos++
			}
			if pos == start {
				return nil, valueError("Empty attribute in format string")
			}
			if obj, err = getAttr(obj, string(rest[start:pos])); err != nil {
				return nil, err
			}
		case '[':
			start := pos
			seen := false
			for pos < len(rest) {
				c := rest[pos]
				pos++
				if c == ']' {
					seen = true
					break
				}
			}
			if !seen {
				return nil, valueError("Missing ']' in format string")
			}
			item := rest[start : pos-1]
			n, err := fieldInteger(item)
			if err != nil {
				return nil, err
			}
			if len(item) == 0 {
				return nil, valueError("Empty attribute in format string")
			}
			if n == -1 {
				obj, err = getItemStr(obj, string(item))
			} else {
				obj, err = getItemIndex(obj, n)
			}
			if err != nil {
				return nil, err
			}
		default:
			return nil, valueError("Only '.' or '[' may follow ']' in format field specifier")
		}
	}
	return obj, nil
}

// fieldInteger is the field-name integer: -1 when s is empty or has a non-decimal code point.
func fieldInteger(s []rune) (int, error) {
	if len(s) == 0 {
		return -1, nil
	}
	acc := 0
	for _, r := range s {
		d := decimalValue(r)
		if d < 0 {
			return -1, nil
		}
		if acc > (math.MaxInt64-d)/10 {
			return -1, valueError("Too many decimal digits in format string")
		}
		acc = acc*10 + d
	}
	return acc, nil
}

// decimalValue is the digit value of a Unicode decimal digit (category Nd), else -1.
func decimalValue(r rune) int {
	if r >= '0' && r <= '9' {
		return int(r - '0')
	}
	if r < 0x80 || !unicode.Is(unicode.Nd, r) {
		return -1
	}
	for _, rg := range unicode.Nd.R16 {
		if r >= rune(rg.Lo) && r <= rune(rg.Hi) {
			return int(r-rune(rg.Lo)) % 10
		}
	}
	for _, rg := range unicode.Nd.R32 {
		if r >= rune(rg.Lo) && r <= rune(rg.Hi) {
			return int(r-rune(rg.Lo)) % 10
		}
	}
	return -1
}

var builtinAttrs = func(lists map[string]string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for tn, l := range lists {
		out[tn] = map[string]bool{}
		for _, a := range strings.Fields(l) {
			out[tn][a] = true
		}
	}
	return out
}(map[string]string{
	"str": "capitalize casefold center count encode endswith expandtabs find format format_map index isalnum " +
		"isalpha isascii isdecimal isdigit isidentifier islower isnumeric isprintable isspace istitle isupper " +
		"join ljust lower lstrip maketrans partition removeprefix removesuffix replace rfind rindex rjust " +
		"rpartition rsplit rstrip split splitlines startswith strip swapcase title translate upper zfill",
	"int": "as_integer_ratio bit_count bit_length conjugate denominator from_bytes imag is_integer numerator " +
		"real to_bytes",
	"bool": "as_integer_ratio bit_count bit_length conjugate denominator from_bytes imag is_integer numerator " +
		"real to_bytes",
	"float": "as_integer_ratio conjugate fromhex hex imag is_integer real",
	"list":  "append clear copy count extend index insert pop remove reverse sort",
	"dict":  "clear copy fromkeys get items keys pop popitem setdefault update values",
})

// ErrUnsupported marks an input whose reference result this package does not reproduce.
var ErrUnsupported = errors.New("pyfmt: unsupported")

func getAttr(obj any, name string) (any, error) {
	tn, err := typeName(obj)
	if err != nil {
		return nil, err
	}
	if len(name) > 4 && strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__") || builtinAttrs[tn][name] {
		return nil, fmt.Errorf("%w: attribute %q of %s", ErrUnsupported, name, tn)
	}
	if ns, ok := obj.(Namespace); ok {
		for i := len(ns) - 1; i >= 0; i-- {
			if ns[i].Name == name {
				return ns[i].Value, nil
			}
		}
	}
	return nil, pyErr("AttributeError", "'"+tn+"' object has no attribute '"+name+"'")
}

func getItemStr(obj any, key string) (any, error) {
	switch v := obj.(type) {
	case Dict:
		if val, ok := v.lookup(key); ok {
			return val, nil
		}
		return nil, pyErr("KeyError", reprString(key))
	case []any:
		return nil, pyErr("TypeError", "list indices must be integers or slices, not str")
	case string:
		return nil, pyErr("TypeError", "string indices must be integers, not 'str'")
	}
	return notSubscriptable(obj)
}

func getItemIndex(obj any, idx int) (any, error) {
	switch v := obj.(type) {
	case []any:
		if idx >= len(v) {
			return nil, pyErr("IndexError", "list index out of range")
		}
		return v[idx], nil
	case string:
		rs := []rune(v)
		if idx >= len(rs) {
			return nil, pyErr("IndexError", "string index out of range")
		}
		return string(rs[idx]), nil
	case Dict:
		if val, ok := v.lookup(idx); ok {
			return val, nil
		}
		return nil, pyErr("KeyError", strconv.Itoa(idx))
	}
	return notSubscriptable(obj)
}

func notSubscriptable(obj any) (any, error) {
	tn, err := typeName(obj)
	if err != nil {
		return nil, err
	}
	return nil, pyErr("TypeError", "'"+tn+"' object is not subscriptable")
}

func (d Dict) lookup(key any) (any, bool) {
	for i := len(d) - 1; i >= 0; i-- {
		if keyEqual(d[i].Key, key) {
			return d[i].Value, true
		}
	}
	return nil, false
}

func keyEqual(a, b any) bool {
	as, aStr := a.(string)
	bs, bStr := b.(string)
	if aStr || bStr {
		return aStr && bStr && as == bs
	}
	ai, aok := intKey(a)
	bi, bok := intKey(b)
	return aok && bok && ai == bi
}

func intKey(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

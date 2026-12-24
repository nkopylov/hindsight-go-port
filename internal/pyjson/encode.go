package pyjson

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Options are the json.dumps keyword arguments. The zero value is NOT Python's default call:
// json.dumps(v) is Options{EnsureASCII: true}.
type Options struct {
	// Separators is (item_separator, key_separator); nil means (", ", ": "), or (",", ": ") with Indent.
	Separators *[2]string
	// Indent is the indent string per level; nil puts everything on one line. See Spaces.
	Indent      *string
	EnsureASCII bool
	SortKeys    bool
	// DefaultStr is default=str: time.Time as str(datetime), other fmt.Stringer values by String().
	DefaultStr bool
}

// Spaces is indent=n.
func Spaces(n int) *string {
	s := strings.Repeat(" ", max(n, 0))
	return &s
}

// Dumps encodes v like json.dumps. Objects are *OrderedMap; a Go map is accepted only with
// SortKeys. Lists are slices; a nil slice encodes as []. Integers may be any Go integer or *big.Int.
func Dumps(v any, o Options) (string, error) {
	e := encoder{o: o, item: ", ", key: ": "}
	if o.Indent != nil {
		e.item = ","
	}
	if o.Separators != nil {
		e.item, e.key = o.Separators[0], o.Separators[1]
	}
	buf := buffers.Get().(*[]byte)
	e.b = (*buf)[:0]
	err := e.value(v, 0)
	out := string(e.b)
	if cap(e.b) <= maxBuffer {
		*buf = e.b
		buffers.Put(buf)
	}
	if err != nil {
		return "", err
	}
	return out, nil
}

type encoder struct {
	o         Options
	item, key string
	b         []byte
}

const maxBuffer = 1 << 20

var buffers = sync.Pool{New: func() any { return new([]byte) }}

func (e *encoder) value(v any, level int) error {
	switch x := v.(type) {
	case nil:
		e.b = append(e.b, "null"...)
	case string:
		return e.str(x)
	case bool:
		e.b = strconv.AppendBool(e.b, x)
	case int:
		e.b = strconv.AppendInt(e.b, int64(x), 10)
	case int64:
		e.b = strconv.AppendInt(e.b, x, 10)
	case float64:
		e.b = append(e.b, floatRepr(x)...)
	case *big.Int:
		if x == nil {
			e.b = append(e.b, "null"...)
		} else {
			e.b = append(e.b, x.String()...)
		}
	case []any:
		return e.list(len(x), func(i int) any { return x[i] }, level)
	case *OrderedMap:
		if x == nil {
			e.b = append(e.b, "null"...)
			return nil
		}
		return e.ordered(x, level)
	default:
		return e.reflected(v, level)
	}
	return nil
}

func (e *encoder) reflected(v any, level int) error {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			e.b = append(e.b, "null"...)
			return nil
		}
		return e.value(rv.Elem().Interface(), level)
	case reflect.String:
		return e.str(rv.String())
	case reflect.Bool:
		e.b = strconv.AppendBool(e.b, rv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		e.b = strconv.AppendInt(e.b, rv.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		e.b = strconv.AppendUint(e.b, rv.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		e.b = append(e.b, floatRepr(rv.Float())...)
	case reflect.Slice:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			return e.fallback(v)
		}
		return e.list(rv.Len(), func(i int) any { return rv.Index(i).Interface() }, level)
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return e.fallback(v)
		}
		if !e.o.SortKeys {
			return typeError("pyjson: %s has no key order; use *OrderedMap or SortKeys", rv.Type())
		}
		keys := make([]string, 0, rv.Len())
		for _, k := range rv.MapKeys() {
			keys = append(keys, k.String())
		}
		return e.dict(keys, func(k string) any {
			return rv.MapIndex(reflect.ValueOf(k).Convert(rv.Type().Key())).Interface()
		}, level)
	default:
		return e.fallback(v)
	}
	return nil
}

func (e *encoder) fallback(v any) error {
	if e.o.DefaultStr {
		switch x := v.(type) {
		case time.Time:
			return e.str(datetimeStr(x))
		case fmt.Stringer:
			return e.str(x.String())
		}
		return typeError("pyjson: no str() for Go type %T", v)
	}
	return typeError("Object of type %s is not JSON serializable", pyTypeName(v))
}

func pyTypeName(v any) string {
	switch v.(type) {
	case time.Time:
		return "datetime"
	case []byte:
		return "bytes"
	}
	if t := reflect.TypeOf(v); t.Name() != "" {
		return t.Name()
	}
	return reflect.TypeOf(v).String()
}

func (e *encoder) open(c byte, level int) (string, int) {
	e.b = append(e.b, c)
	if e.o.Indent == nil {
		return "", level
	}
	level++
	nl := "\n" + strings.Repeat(*e.o.Indent, level)
	e.b = append(e.b, nl...)
	return nl, level
}

func (e *encoder) close(c byte, level int) {
	if e.o.Indent != nil {
		e.b = append(e.b, "\n"+strings.Repeat(*e.o.Indent, level-1)...)
	}
	e.b = append(e.b, c)
}

func (e *encoder) list(n int, at func(int) any, level int) error {
	if n == 0 {
		e.b = append(e.b, "[]"...)
		return nil
	}
	nl, level := e.open('[', level)
	for i := range n {
		if i > 0 {
			e.b = append(append(e.b, e.item...), nl...)
		}
		if err := e.value(at(i), level); err != nil {
			return err
		}
	}
	e.close(']', level)
	return nil
}

func (e *encoder) dict(keys []string, get func(string) any, level int) error {
	if len(keys) == 0 {
		e.b = append(e.b, "{}"...)
		return nil
	}
	if e.o.SortKeys {
		keys = slices.Sorted(slices.Values(keys))
	}
	return e.entries(len(keys), func(i int) (string, any) { return keys[i], get(keys[i]) }, level)
}

func (e *encoder) ordered(m *OrderedMap, level int) error {
	if len(m.keys) == 0 {
		e.b = append(e.b, "{}"...)
		return nil
	}
	if e.o.SortKeys {
		return e.dict(m.keys, func(k string) any { v, _ := m.Get(k); return v }, level)
	}
	return e.entries(len(m.keys), func(i int) (string, any) { return m.keys[i], m.vals[i] }, level)
}

func (e *encoder) entries(n int, at func(int) (string, any), level int) error {
	nl, level := e.open('{', level)
	for i := range n {
		k, v := at(i)
		if i > 0 {
			e.b = append(append(e.b, e.item...), nl...)
		}
		if err := e.str(k); err != nil {
			return err
		}
		e.b = append(e.b, e.key...)
		if err := e.value(v, level); err != nil {
			return err
		}
	}
	e.close('}', level)
	return nil
}

const hexDigits = "0123456789abcdef"

func (e *encoder) u4(c rune) {
	e.b = append(e.b, `\u`...)
	for shift := 12; shift >= 0; shift -= 4 {
		e.b = append(e.b, hexDigits[c>>shift&0xf])
	}
}

func (e *encoder) str(s string) error {
	e.b = append(e.b, '"')
	for i := 0; i < len(s); {
		plain := i
		for plain < len(s) && s[plain] >= 0x20 && s[plain] <= 0x7e && s[plain] != '"' && s[plain] != '\\' {
			plain++
		}
		if plain > i {
			e.b = append(e.b, s[i:plain]...)
			i = plain
			continue
		}
		c, n := decodeRune(s[i:])
		if c < 0 {
			return &Error{Class: "ValueError", Msg: fmt.Sprintf("pyjson: invalid UTF-8 at byte %d of a string", i)}
		}
		switch {
		case c == '"':
			e.b = append(e.b, `\"`...)
		case c == '\\':
			e.b = append(e.b, `\\`...)
		case c == '\n':
			e.b = append(e.b, `\n`...)
		case c == '\r':
			e.b = append(e.b, `\r`...)
		case c == '\t':
			e.b = append(e.b, `\t`...)
		case c == '\b':
			e.b = append(e.b, `\b`...)
		case c == '\f':
			e.b = append(e.b, `\f`...)
		case c < 0x20:
			e.u4(c)
		case c <= 0x7e || !e.o.EnsureASCII:
			e.b = append(e.b, s[i:i+n]...)
		case c >= 0x10000:
			c -= 0x10000
			e.u4(0xd800 | c>>10)
			e.u4(0xdc00 | c&0x3ff)
		default:
			e.u4(c)
		}
		i += n
	}
	e.b = append(e.b, '"')
	return nil
}

// floatRepr is float.__repr__ plus json's NaN/Infinity spellings.
func floatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	mant, exp, _ := strings.Cut(s, "e")
	e, _ := strconv.Atoi(exp)
	decpt := e + 1
	if decpt <= -4 || decpt > 16 {
		return s
	}
	sign := ""
	if mant[0] == '-' {
		sign, mant = "-", mant[1:]
	}
	digits := strings.Replace(mant, ".", "", 1)
	switch {
	case decpt <= 0:
		return sign + "0." + strings.Repeat("0", -decpt) + digits
	case decpt >= len(digits):
		return sign + digits + strings.Repeat("0", decpt-len(digits)) + ".0"
	default:
		return sign + digits[:decpt] + "." + digits[decpt:]
	}
}

// datetimeStr is str() of an aware datetime with t's UTC offset; nanoseconds are cut to microseconds.
func datetimeStr(t time.Time) string {
	s := fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d", t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second())
	if us := t.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	_, off := t.Zone()
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	s += fmt.Sprintf("%c%02d:%02d", sign, off/3600, off/60%60)
	if off%60 != 0 {
		s += fmt.Sprintf(":%02d", off%60)
	}
	return s
}

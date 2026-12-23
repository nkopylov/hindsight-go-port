package apiresp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Appender appends its JSON encoding to dst.
type Appender interface {
	AppendJSON(dst []byte) ([]byte, error)
}

// Model is a generated response struct.
type Model interface {
	Appender
	json.Unmarshaler
}

// Marshal encodes v as the response body FastAPI would send.
func Marshal(v Appender) ([]byte, error) {
	buf := buffers.Get().(*[]byte)
	b, err := v.AppendJSON((*buf)[:0])
	if err != nil {
		buffers.Put(buf)
		return nil, err
	}
	out := bytes.Clone(b)
	if cap(b) <= maxBuffer {
		*buf = b
		buffers.Put(buf)
	}
	return out, nil
}

const maxBuffer = 1 << 20

var buffers = sync.Pool{New: func() any { return new([]byte) }}

const hexDigits = "0123456789abcdef"

// appendString quotes s the way pydantic-core does: only ", \ and C0 controls are escaped. A
// string that is not valid UTF-8 cannot be serialized (in Python, a lone surrogate).
func appendString(b []byte, s string) ([]byte, error) {
	if !utf8.ValidString(s) {
		return nil, fmt.Errorf("apiresp: string is not valid UTF-8: %q", s)
	}
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		b = append(b, s[start:i]...)
		switch c {
		case '"', '\\':
			b = append(b, '\\', c)
		case '\b':
			b = append(b, '\\', 'b')
		case '\f':
			b = append(b, '\\', 'f')
		case '\n':
			b = append(b, '\\', 'n')
		case '\r':
			b = append(b, '\\', 'r')
		case '\t':
			b = append(b, '\\', 't')
		default:
			b = append(b, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
		}
		start = i + 1
	}
	return append(append(b, s[start:]...), '"'), nil
}

// Float is a float field. NaN and the infinities encode as null, and a null decodes as NaN.
type Float float64

func (f Float) AppendJSON(b []byte) ([]byte, error) { return appendFloat(b, float64(f)), nil }

func (f *Float) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*f = Float(math.NaN())
		return nil
	}
	v, err := strconv.ParseFloat(string(data), 64)
	*f = Float(v)
	return err
}

// appendFloat writes the shortest round-trip digits: positional while the decimal exponent is in
// [-5, 15], otherwise d.ddde±x; a whole number keeps ".0".
func appendFloat(b []byte, f float64) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return append(b, "null"...)
	}
	e := strconv.AppendFloat(nil, f, 'e', -1, 64)
	if e[0] == '-' {
		b = append(b, '-')
		e = e[1:]
	}
	mant, exp, _ := strings.Cut(string(e), "e")
	digits := strings.Replace(mant, ".", "", 1)
	x, _ := strconv.Atoi(exp)
	switch {
	case x >= -5 && x < 0:
		b = append(b, "0."...)
		b = append(b, strings.Repeat("0", -x-1)...)
		return append(b, digits...)
	case x >= 0 && x <= 15:
		if len(digits) <= x+1 {
			b = append(b, digits...)
			b = append(b, strings.Repeat("0", x+1-len(digits))...)
			return append(b, ".0"...)
		}
		b = append(b, digits[:x+1]...)
		b = append(b, '.')
		return append(b, digits[x+1:]...)
	}
	b = append(b, mant...)
	b = append(b, 'e')
	if x >= 0 {
		b = append(b, '+')
	}
	return strconv.AppendInt(b, int64(x), 10)
}

// PydanticTime is a datetime field: offset zero as Z, any other offset as ±HH:MM with the seconds
// dropped (so under a minute gives ±00:00), microseconds only when non-zero. Naive is a datetime
// without tzinfo.
type PydanticTime struct {
	time.Time
	Naive bool
}

func (t PydanticTime) AppendJSON(b []byte) ([]byte, error) {
	b = append(b, '"')
	b = t.AppendFormat(b, "2006-01-02T15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		b = fmt.Appendf(b, ".%06d", us)
	}
	if !t.Naive {
		name, off := t.Zone()
		switch {
		case off == 0 && (name == "+00:00" || name == "-00:00"):
			b = append(b, name...)
		case off == 0:
			b = append(b, 'Z')
		case off < 0:
			b = fmt.Appendf(b, "-%02d:%02d", -off/3600, -off%3600/60)
		default:
			b = fmt.Appendf(b, "+%02d:%02d", off/3600, off%3600/60)
		}
	}
	return append(b, '"'), nil
}

func (t *PydanticTime) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if v, err := time.Parse("2006-01-02T15:04:05.999999Z07:00", s); err == nil {
		if zone := s[len(s)-6:]; zone == "+00:00" || zone == "-00:00" {
			v = v.In(time.FixedZone(zone, 0))
		}
		*t = PydanticTime{Time: v}
		return nil
	}
	v, err := time.Parse("2006-01-02T15:04:05.999999", s)
	*t = PydanticTime{Time: v, Naive: true}
	return err
}

// Any is a value of an untyped field (Any, a union of several types) as pydantic serializes the
// Python object: nil, bool, string, int, int64, *big.Int, float64, Float, []any,
// *pyjson.OrderedMap, or an Appender.
type Any struct{ V any }

func (a Any) AppendJSON(b []byte) ([]byte, error) { return appendValue(b, a.V) }

func (a *Any) UnmarshalJSON(data []byte) error {
	v, err := pyjson.Loads(data)
	a.V = v
	return err
}

func appendValue(b []byte, v any) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return append(b, "null"...), nil
	case Appender:
		return x.AppendJSON(b)
	case string:
		return appendString(b, x)
	case bool:
		return strconv.AppendBool(b, x), nil
	case int:
		return strconv.AppendInt(b, int64(x), 10), nil
	case int64:
		return strconv.AppendInt(b, x, 10), nil
	case *big.Int:
		return x.Append(b, 10), nil
	case float64:
		return appendFloat(b, x), nil
	case []any:
		b = append(b, '[')
		for i, e := range x {
			if i > 0 {
				b = append(b, ',')
			}
			var err error
			if b, err = appendValue(b, e); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	case *pyjson.OrderedMap:
		b = append(b, '{')
		i := 0
		for k, e := range x.All() {
			if i > 0 {
				b = append(b, ',')
			}
			i++
			var err error
			if b, err = appendString(b, k); err != nil {
				return nil, err
			}
			b = append(b, ':')
			if b, err = appendValue(b, e); err != nil {
				return nil, err
			}
		}
		return append(b, '}'), nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return append(b, "null"...), nil
		}
		return appendValue(b, rv.Elem().Interface())
	case reflect.Slice:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			break
		}
		b = append(b, '[')
		for i := range rv.Len() {
			if i > 0 {
				b = append(b, ',')
			}
			var err error
			if b, err = appendValue(b, rv.Index(i).Interface()); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	case reflect.String:
		return appendString(b, rv.String())
	}
	return nil, fmt.Errorf("apiresp: cannot encode %T", v)
}

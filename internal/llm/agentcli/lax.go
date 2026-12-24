package agentcli

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// fields reads an object the way a Pydantic model with defaults does: an absent field keeps its default, and
// one that does not convert makes the whole object unusable (bad).
type fields struct {
	m   *pyjson.OrderedMap
	bad bool
}

func fieldsOf(v any) *fields {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return &fields{m: pyjson.NewOrderedMap(), bad: true}
	}
	return &fields{m: m}
}

func (f *fields) str(key string) string {
	v, ok := f.m.Get(key)
	if !ok {
		return ""
	}
	s, ok := v.(string)
	f.bad = f.bad || !ok
	return s
}

func (f *fields) int(key string) int64 {
	v, ok := f.m.Get(key)
	if !ok {
		return 0
	}
	n, ok := laxInt(v)
	f.bad = f.bad || !ok
	return n
}

func (f *fields) bool(key string) bool {
	v, ok := f.m.Get(key)
	if !ok {
		return false
	}
	b, ok := laxBool(v)
	f.bad = f.bad || !ok
	return b
}

func (f *fields) object(key string) *fields {
	v, ok := f.m.Get(key)
	if !ok {
		return &fields{m: pyjson.NewOrderedMap()}
	}
	return fieldsOf(v)
}

func laxInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case float64:
		return int64(x), x == math.Trunc(x) && math.Abs(x) < 1<<63
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n, err == nil
	}
	return 0, false
}

func laxBool(v any) (value, ok bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		x = strings.ToLower(x)
		value = slices.Contains([]string{"1", "true", "t", "yes", "y", "on"}, x)
		return value, value || slices.Contains([]string{"0", "false", "f", "no", "n", "off"}, x)
	}
	n, isInt := laxInt(v)
	return n == 1, isInt && (n == 0 || n == 1)
}

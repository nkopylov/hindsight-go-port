package present

import (
	"fmt"
	"math"
	"math/big"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// pyStr is str(v) for the scalar values an id can be.
func pyStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case *big.Int:
		return x.String()
	case float64:
		return pyfmt.FloatRepr(x)
	case []any, *pyjson.OrderedMap:
		return pyval.Repr(x)
	}
	return fmt.Sprint(v)
}

// pyEqual is a == b.
func pyEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !pyEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case *pyjson.OrderedMap:
		y, ok := b.(*pyjson.OrderedMap)
		if !ok || x == nil || y == nil {
			return ok && x == y
		}
		if x.Len() != y.Len() {
			return false
		}
		for k, v := range x.All() {
			w, ok := y.Get(k)
			if !ok || !pyEqual(v, w) {
				return false
			}
		}
		return true
	}
	return numEqual(a, b)
}

func numEqual(a, b any) bool {
	fa, aFloat := a.(float64)
	fb, bFloat := b.(float64)
	ia, aInt := pyval.BigInt(a)
	ib, bInt := pyval.BigInt(b)
	switch {
	case aFloat && bFloat:
		return fa == fb
	case aInt && bInt:
		return ia.Cmp(ib) == 0
	case aFloat && bInt:
		return floatEqualsInt(fa, ib)
	case aInt && bFloat:
		return floatEqualsInt(fb, ia)
	}
	return false
}

func floatEqualsInt(f float64, i *big.Int) bool {
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return false
	}
	fi, _ := new(big.Float).SetFloat64(f).Int(nil)
	return fi.Cmp(i) == 0
}

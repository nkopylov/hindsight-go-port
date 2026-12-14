package refresh

import (
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const minRefreshIntervalBankKey = "mental_model_min_refresh_interval_seconds"

// decimalDigit is the value of a Unicode Nd rune; Nd runes come in aligned runs of ten.
func decimalDigit(r rune) (byte, bool) {
	if !unicode.IsDigit(r) {
		return 0, false
	}
	start := r
	for start > 0 && unicode.IsDigit(start-1) {
		start--
	}
	return byte((r - start) % 10), true
}

// intFromString is int(s): surrounding whitespace, one sign, Unicode decimal digits, single
// underscores between digits.
func intFromString(s string) (*big.Int, bool) {
	rs := []rune(strings.TrimFunc(s, unicode.IsSpace))
	neg, i := false, 0
	if i < len(rs) && (rs[i] == '+' || rs[i] == '-') {
		neg, i = rs[i] == '-', i+1
	}
	var digits []byte
	prevDigit := false
	for ; i < len(rs); i++ {
		if rs[i] == '_' {
			if !prevDigit {
				return nil, false
			}
			prevDigit = false
			continue
		}
		d, ok := decimalDigit(rs[i])
		if !ok {
			return nil, false
		}
		digits = append(digits, '0'+d)
		prevDigit = true
	}
	if len(digits) == 0 || !prevDigit {
		return nil, false
	}
	n, _ := new(big.Int).SetString(string(digits), 10)
	if neg {
		n.Neg(n)
	}
	return n, true
}

// pyInt is int(v) for a decoded JSON value; ok is false where int() raises TypeError or
// ValueError, err is set where it raises anything else.
func pyInt(v any) (n *big.Int, ok bool, err error) {
	switch x := v.(type) {
	case bool:
		if x {
			return big.NewInt(1), true, nil
		}
		return big.NewInt(0), true, nil
	case float64:
		if math.IsNaN(x) {
			return nil, false, nil
		}
		if math.IsInf(x, 0) {
			return nil, false, &pyval.Exception{Class: "OverflowError", Msg: "cannot convert float infinity to integer"}
		}
		n, _ := big.NewFloat(math.Trunc(x)).Int(nil)
		return n, true, nil
	case string:
		n, ok := intFromString(x)
		return n, ok, nil
	}
	if n, isInt := pyval.BigInt(v); isInt {
		return n, true, nil
	}
	return nil, false, nil
}

func clampSeconds(n *big.Int) int64 {
	if n.Sign() <= 0 {
		return 0
	}
	if !n.IsInt64() {
		return math.MaxInt64
	}
	return n.Int64()
}

// ResolveMinRefreshInterval is how many seconds an automatic refresh must stay apart from the
// last one: trigger.min_refresh_interval_seconds when set (0 included), else the bank's
// mental_model_min_refresh_interval_seconds; a value int() rejects is skipped with a warning.
// trigger is the stored value: a decoded object, its JSON text, or nil.
func ResolveMinRefreshInterval(trigger any, bankConfig *pyjson.OrderedMap) (int64, error) {
	if s, ok := trigger.(string); ok {
		v, err := pyjson.LoadsString(s)
		if err != nil {
			v = nil
		}
		trigger = v
	}
	var perModel any
	if pyval.Truthy(trigger) {
		m, ok := trigger.(*pyjson.OrderedMap)
		if !ok {
			return 0, &pyval.Exception{Class: "AttributeError", Msg: fmt.Sprintf("'%s' object has no attribute 'get'", pyval.TypeName(trigger))}
		}
		perModel, _ = m.Get("min_refresh_interval_seconds")
	}
	if perModel != nil {
		n, ok, err := pyInt(perModel)
		if err != nil {
			return 0, err
		}
		if ok {
			return clampSeconds(n), nil
		}
		slog.Warn(fmt.Sprintf("Ignoring non-numeric trigger.min_refresh_interval_seconds=%s; falling back to the bank setting", pyval.Repr(perModel)))
	}
	var fromBank any = int64(0)
	if bankConfig != nil {
		if v, ok := bankConfig.Get(minRefreshIntervalBankKey); ok {
			fromBank = v
		}
	}
	if !pyval.Truthy(fromBank) {
		fromBank = int64(0)
	}
	n, ok, err := pyInt(fromBank)
	if err != nil {
		return 0, err
	}
	if !ok {
		slog.Warn(fmt.Sprintf("Ignoring non-numeric mental_model_min_refresh_interval_seconds=%s; no minimum refresh interval will be applied", pyval.Repr(fromBank)))
		return 0, nil
	}
	return clampSeconds(n), nil
}

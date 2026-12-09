package errspec

import (
	"errors"
	"math"
	"math/big"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

var (
	// errValidated is a pydantic spec whose JSON the test model accepts.
	errValidated = errors.New("errspec: pydantic spec validated")
	// laxIntString is a string lax mode reads as an int, once trimmed of whitespace.
	laxIntString = regexp.MustCompile(`^[+-]?[0-9](_?[0-9])*(\.0+)?$`)
)

// factValidation validates the JSON text against the spec's test model Fact{text: str, count: int}
// in lax mode and returns its ValidationError.
func factValidation(text string) (error, error) {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return nil, err
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return &pyerrors.ValidationError{Title: "Fact", Errors: []pyerrors.LineError{{
			Type: "model_type", Msg: "Input should be a valid dictionary or instance of Fact", Input: pyValue(v)}}}, nil
	}
	var errs []pyerrors.LineError
	field := func(name string, check func(any) (string, string)) {
		x, ok := m.Get(name)
		if !ok {
			errs = append(errs, pyerrors.LineError{Loc: []any{name}, Type: "missing", Msg: "Field required", Input: pyValue(m)})
			return
		}
		if typ, msg := check(x); typ != "" {
			errs = append(errs, pyerrors.LineError{Loc: []any{name}, Type: typ, Msg: msg, Input: pyValue(x)})
		}
	}
	field("text", func(x any) (string, string) {
		if _, ok := x.(string); ok {
			return "", ""
		}
		return "string_type", "Input should be a valid string"
	})
	field("count", func(x any) (string, string) {
		switch n := x.(type) {
		case int64, *big.Int, bool:
			return "", ""
		case float64:
			switch {
			case math.IsInf(n, 0) || math.IsNaN(n):
				return "finite_number", "Input should be a finite number"
			case n != math.Trunc(n):
				return "int_from_float", "Input should be a valid integer, got a number with a fractional part"
			case math.Abs(n) >= math.Ldexp(1, 63):
				return "int_parsing_size", "Unable to parse input string as an integer, exceeded maximum size"
			}
			return "", ""
		case string:
			if laxIntString.MatchString(strings.TrimSpace(n)) {
				return "", ""
			}
			return "int_parsing", "Input should be a valid integer, unable to parse string as an integer"
		}
		return "int_type", "Input should be a valid integer"
	})
	if len(errs) == 0 {
		return nil, errValidated
	}
	return &pyerrors.ValidationError{Title: "Fact", Errors: errs}, nil
}

// pyValue is v with every JSON object as a pyfmt.Dict.
func pyValue(v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		d := pyfmt.Dict{}
		for k, val := range x.All() {
			d = append(d, pyfmt.Item{Key: k, Value: pyValue(val)})
		}
		return d
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = pyValue(e)
		}
		return out
	}
	return v
}

package binding

import (
	"math/big"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// validatorFunc is a pydantic validator function the reference models use, by qualified name.
// For after/plain validators in is the inner result (plain: the raw input).
type validatorFunc func(f *Function, in any) (any, []ErrorDetail)

var functions = map[string]validatorFunc{
	"hindsight_api.pagination.trim_to.<locals>.<lambda>": trimTo,
	"fastapi.datastructures.UploadFile._validate":        uploadValidate,
}

func (v *validator) function(s *Schema, in any) (any, []ErrorDetail) {
	if s.Function == nil {
		return nil, errUnsupported(s.Type, in)
	}
	fn, ok := functions[s.Function.Name]
	if !ok {
		return nil, errUnsupported("validator "+s.Function.Name, in)
	}
	fi := s.Function
	if fi.Type == "with-info" && v.field != "" {
		c := *fi
		c.FieldName = v.field
		fi = &c
	}
	switch s.Type {
	case "function-after":
		out, errs := v.validate(s.Schema, in)
		if len(errs) > 0 {
			return nil, errs
		}
		res, errs := fn(fi, out)
		for i := range errs {
			if len(errs[i].Loc) == 0 {
				errs[i].Input = in
			}
		}
		return res, errs
	case "function-before":
		out, errs := fn(fi, in)
		if len(errs) > 0 {
			return nil, errs
		}
		return v.validate(s.Schema, out)
	case "function-plain":
		v.seen(lax)
		return fn(fi, in)
	}
	return nil, errUnsupported(s.Type+" "+s.Function.Name, in)
}

func valueError(in any, msg string) []ErrorDetail {
	return []ErrorDetail{{Type: "value_error", Msg: "Value error, " + msg, Input: in, Ctx: ctx("error", pyjson.NewOrderedMap())}}
}

func trimTo(f *Function, in any) (any, []ErrorDetail) {
	if f.Cap == nil {
		return in, nil
	}
	switch x := in.(type) {
	case int64:
		return min(x, *f.Cap), nil
	case *big.Int:
		if x.Cmp(big.NewInt(*f.Cap)) > 0 {
			return *f.Cap, nil
		}
	}
	return in, nil
}

func uploadValidate(_ *Function, in any) (any, []ErrorDetail) {
	if u, ok := in.(*Upload); ok {
		return u, nil
	}
	return nil, valueError(in, "Expected UploadFile, received: <class '"+pyTypeName(in)+"'>")
}

func pyTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case int64, *big.Int:
		return "int"
	case float64:
		return "float"
	case []any:
		return "list"
	case *pyjson.OrderedMap:
		return "dict"
	case []byte:
		return "bytes"
	}
	return "object"
}

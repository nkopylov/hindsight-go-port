package binding

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Values flowing through validation are what json.loads, a query string or a form yields:
// nil, bool, string, int64, *big.Int, float64, []any, *pyjson.OrderedMap, []byte (an unparsed
// body), *Upload; validated models become *Model.

// Upload is a multipart file part (FastAPI's UploadFile).
type Upload struct {
	Filename    string
	ContentType string
	Data        []byte
}

// Model is a validated pydantic model: every field in declaration order (defaults included) and
// the names the input set (model_fields_set), in field order.
type Model struct {
	Class  string
	Fields *pyjson.OrderedMap
	Set    []string
	// DumpKeys are the field names a dump writes under another key (serialize_by_alias).
	DumpKeys map[string]string
}

// Dump is model_dump(mode="json") for the value kinds a request model holds.
func (m *Model) Dump() *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.Fields.All() {
		if a, ok := m.DumpKeys[k]; ok {
			k = a
		}
		out.Set(k, dumpValue(v))
	}
	return out
}

// SetFields is the input-set fields only, dumped; what a request model decodes from.
func (m *Model) SetFields() *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for _, k := range m.Set {
		v, _ := m.Fields.Get(k)
		out.Set(k, dumpValue(v))
	}
	return out
}

func dumpValue(v any) any {
	switch x := v.(type) {
	case *Model:
		return x.Dump()
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = dumpValue(e)
		}
		return out
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, dumpValue(e))
		}
		return out
	case DateTime:
		return x.JSON()
	}
	return v
}

type exactness int

const (
	lax exactness = iota
	strictMatch
	exact
)

type validator struct {
	fromAttributes bool
	exact          exactness
	// field is the model field being validated, for with-info validators.
	field string
}

func (v *validator) seen(e exactness) {
	v.exact = min(v.exact, e)
}

// errUnsupported marks a schema node or validator function the port does not implement; it
// surfaces as an error type no reference response has, so tests catch it.
func errUnsupported(what string, in any) []ErrorDetail {
	return []ErrorDetail{{Type: "unsupported:" + what, Msg: "unsupported " + what, Input: in}}
}

func (v *validator) validate(s *Schema, in any) (any, []ErrorDetail) {
	switch s.Type {
	case "any":
		return in, nil
	case "none":
		if in == nil {
			return nil, nil
		}
		return nil, []ErrorDetail{newErr("none_required", in, nil)}
	case "default":
		return v.validate(s.Schema, in)
	case "nullable":
		if in == nil {
			return nil, nil
		}
		return v.validate(s.Schema, in)
	case "definitions":
		return v.validate(s.Schema, in)
	case "definition-ref":
		d := definition(s.SchemaRef)
		if d == nil {
			return nil, errUnsupported("definition "+s.SchemaRef, in)
		}
		return v.validate(d, in)
	case "str":
		return v.str(s, in)
	case "int":
		return v.int(s, in)
	case "float":
		return v.float(s, in)
	case "bool":
		return v.bool(s, in)
	case "list":
		return v.list(s, in)
	case "dict":
		return v.dict(s, in)
	case "literal":
		return v.literal(s, in)
	case "enum":
		return v.enum(s, in)
	case "union":
		return v.union(s, in)
	case "tagged-union":
		return v.taggedUnion(s, in)
	case "model":
		return v.model(s, in)
	case "datetime":
		return v.datetime(s, in)
	case "function-after", "function-before", "function-plain", "function-wrap":
		return v.function(s, in)
	}
	return nil, errUnsupported(s.Type, in)
}

func (v *validator) str(s *Schema, in any) (any, []ErrorDetail) {
	var out string
	switch x := in.(type) {
	case string:
		out = x
		v.seen(exact)
	case []byte:
		if s.Strict || !utf8.Valid(x) {
			if s.Strict {
				return nil, []ErrorDetail{newErr("string_type", in, nil)}
			}
			return nil, []ErrorDetail{newErr("string_unicode", in, nil)}
		}
		out = string(x)
		v.seen(lax)
	default:
		return nil, []ErrorDetail{newErr("string_type", in, nil)}
	}
	if s.StripWhitespace {
		out = strings.TrimFunc(out, unicode.IsSpace)
	}
	if s.ToLower {
		out = pyfmt.Lower(out)
	}
	if s.ToUpper {
		out = pyfmt.Upper(out)
	}
	n := int64(pyfmt.Len(out))
	if s.MinLength != nil && n < int64(*s.MinLength) {
		return nil, []ErrorDetail{newErr("string_too_short", in, ctx("min_length", int64(*s.MinLength)))}
	}
	if s.MaxLength != nil && n > int64(*s.MaxLength) {
		return nil, []ErrorDetail{newErr("string_too_long", in, ctx("max_length", int64(*s.MaxLength)))}
	}
	return out, nil
}

// trimSpace is Rust's str::trim (the White_Space property).
func trimSpace(s string) string {
	return strings.TrimFunc(s, unicode.IsSpace)
}

func (v *validator) int(s *Schema, in any) (any, []ErrorDetail) {
	var out any
	switch x := in.(type) {
	case int64, *big.Int:
		out = x
		v.seen(exact)
	case bool:
		if s.Strict {
			return nil, []ErrorDetail{newErr("int_type", in, nil)}
		}
		out = int64(0)
		if x {
			out = int64(1)
		}
		v.seen(lax)
	case float64:
		if s.Strict {
			return nil, []ErrorDetail{newErr("int_type", in, nil)}
		}
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, []ErrorDetail{newErr("finite_number", in, nil)}
		}
		if x != math.Trunc(x) {
			return nil, []ErrorDetail{newErr("int_from_float", in, nil)}
		}
		out = floatToInt(x)
		v.seen(lax)
	case string:
		if s.Strict {
			return nil, []ErrorDetail{newErr("int_type", in, nil)}
		}
		n, typ := strInt(x)
		if typ != "" {
			return nil, []ErrorDetail{newErr(typ, in, nil)}
		}
		out = n
		v.seen(lax)
	default:
		return nil, []ErrorDetail{newErr("int_type", in, nil)}
	}
	if e := numberConstraints(s, in, out); e != nil {
		return nil, []ErrorDetail{*e}
	}
	return out, nil
}

func floatToInt(x float64) any {
	if x >= -9.2e18 && x <= 9.2e18 {
		return int64(x)
	}
	b, _ := new(big.Float).SetFloat64(x).Int(nil)
	return b
}

func normInt(b *big.Int) any {
	if b.IsInt64() {
		return b.Int64()
	}
	return b
}

// strInt parses a lax integer string: surrounding whitespace ignored, an optional sign, digits
// with single inner underscores, and a fraction of zeros only.
func strInt(s string) (any, string) {
	t := trimSpace(s)
	if len(t) > 4300 {
		return nil, "int_parsing_size"
	}
	if strings.Contains(t, "_") {
		for i := 0; i < len(t); i++ {
			if t[i] == '_' && (i == 0 || i == len(t)-1 || !isDigit(t[i-1]) || !isDigit(t[i+1])) {
				return nil, "int_parsing"
			}
		}
		t = strings.ReplaceAll(t, "_", "")
	}
	if n, ok := parseInt(t); ok {
		return n, ""
	}
	if i := strings.IndexByte(t, '.'); i >= 0 && i < len(t)-1 && strings.Trim(t[i+1:], "0") == "" {
		if n, ok := parseInt(t[:i]); ok {
			return n, ""
		}
	}
	return nil, "int_parsing"
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func parseInt(t string) (any, bool) {
	digits := strings.TrimLeft(t, "+-")
	if len(t)-len(digits) > 1 || digits == "" {
		return nil, false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return nil, false
		}
	}
	b, ok := new(big.Int).SetString(strings.TrimPrefix(t, "+"), 10)
	if !ok {
		return nil, false
	}
	return normInt(b), true
}

func (v *validator) float(s *Schema, in any) (any, []ErrorDetail) {
	var out float64
	switch x := in.(type) {
	case float64:
		out = x
		v.seen(exact)
	case int64:
		out = float64(x)
		v.seen(strictMatch)
	case *big.Int:
		out, _ = new(big.Float).SetInt(x).Float64()
		v.seen(strictMatch)
	case bool:
		if s.Strict {
			return nil, []ErrorDetail{newErr("float_type", in, nil)}
		}
		if x {
			out = 1
		}
		v.seen(lax)
	case string:
		if s.Strict {
			return nil, []ErrorDetail{newErr("float_type", in, nil)}
		}
		f, err := strconv.ParseFloat(trimSpace(x), 64)
		if err != nil && !isRangeErr(err) {
			return nil, []ErrorDetail{newErr("float_parsing", in, nil)}
		}
		out = f
		v.seen(lax)
	default:
		return nil, []ErrorDetail{newErr("float_type", in, nil)}
	}
	if e := numberConstraints(s, in, out); e != nil {
		return nil, []ErrorDetail{*e}
	}
	return out, nil
}

func isRangeErr(err error) bool {
	ne, ok := err.(*strconv.NumError)
	return ok && ne.Err == strconv.ErrRange
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case *big.Int:
		f, _ := new(big.Float).SetInt(x).Float64()
		return f
	case float64:
		return x
	}
	return math.NaN()
}

func cmpNum(a any, b json.RawMessage) (int, any) {
	lim, err := pyjson.Loads(b)
	if err != nil {
		return 0, nil
	}
	ai, aInt := asBig(a)
	bi, bInt := asBig(lim)
	if aInt && bInt {
		return ai.Cmp(bi), lim
	}
	af, bf := toFloat(a), toFloat(lim)
	switch {
	case af < bf:
		return -1, lim
	case af > bf:
		return 1, lim
	}
	return 0, lim
}

func asBig(v any) (*big.Int, bool) {
	switch x := v.(type) {
	case int64:
		return big.NewInt(x), true
	case *big.Int:
		return x, true
	}
	return nil, false
}

func numberConstraints(s *Schema, in, out any) *ErrorDetail {
	checks := []struct {
		raw  json.RawMessage
		typ  string
		key  string
		fail func(int) bool
	}{
		{s.Gt, "greater_than", "gt", func(c int) bool { return c <= 0 }},
		{s.Ge, "greater_than_equal", "ge", func(c int) bool { return c < 0 }},
		{s.Lt, "less_than", "lt", func(c int) bool { return c >= 0 }},
		{s.Le, "less_than_equal", "le", func(c int) bool { return c > 0 }},
	}
	for _, c := range checks {
		if c.raw == nil {
			continue
		}
		cmp, lim := cmpNum(out, c.raw)
		if c.fail(cmp) {
			e := newErr(c.typ, in, ctx(c.key, lim))
			return &e
		}
	}
	return nil
}

var (
	trueStrings  = map[string]bool{"1": true, "on": true, "t": true, "true": true, "y": true, "yes": true}
	falseStrings = map[string]bool{"0": true, "off": true, "f": true, "false": true, "n": true, "no": true}
)

func (v *validator) bool(s *Schema, in any) (any, []ErrorDetail) {
	switch x := in.(type) {
	case bool:
		v.seen(exact)
		return x, nil
	case int64:
		if !s.Strict && (x == 0 || x == 1) {
			v.seen(lax)
			return x == 1, nil
		}
		if s.Strict {
			return nil, []ErrorDetail{newErr("bool_type", in, nil)}
		}
		return nil, []ErrorDetail{newErr("bool_parsing", in, nil)}
	case float64:
		if !s.Strict && (x == 0 || x == 1) {
			v.seen(lax)
			return x == 1, nil
		}
		if !s.Strict && x == math.Trunc(x) && !math.IsInf(x, 0) {
			return nil, []ErrorDetail{newErr("bool_parsing", in, nil)}
		}
	case string:
		if s.Strict {
			return nil, []ErrorDetail{newErr("bool_type", in, nil)}
		}
		l := strings.ToLower(x)
		switch {
		case trueStrings[l]:
			v.seen(lax)
			return true, nil
		case falseStrings[l]:
			v.seen(lax)
			return false, nil
		}
		return nil, []ErrorDetail{newErr("bool_parsing", in, nil)}
	}
	return nil, []ErrorDetail{newErr("bool_type", in, nil)}
}

func (v *validator) list(s *Schema, in any) (any, []ErrorDetail) {
	items, ok := in.([]any)
	if !ok {
		return nil, []ErrorDetail{newErr("list_type", in, nil)}
	}
	out := make([]any, 0, len(items))
	var errs []ErrorDetail
	for i, it := range items {
		if s.ItemsSchema == nil {
			out = append(out, it)
			continue
		}
		o, e := v.validate(s.ItemsSchema, it)
		if len(e) > 0 {
			errs = append(errs, withLoc(e, int64(i))...)
			continue
		}
		out = append(out, o)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	n := int64(len(out))
	if s.MinLength != nil && n < int64(*s.MinLength) {
		return nil, []ErrorDetail{newErr("too_short", in, ctx("field_type", "List", "min_length", int64(*s.MinLength), "actual_length", n))}
	}
	if s.MaxLength != nil && n > int64(*s.MaxLength) {
		return nil, []ErrorDetail{newErr("too_long", in, ctx("field_type", "List", "max_length", int64(*s.MaxLength), "actual_length", n))}
	}
	return out, nil
}

func (v *validator) dict(s *Schema, in any) (any, []ErrorDetail) {
	m, ok := in.(*pyjson.OrderedMap)
	if !ok {
		return nil, []ErrorDetail{newErr("dict_type", in, nil)}
	}
	out := pyjson.NewOrderedMap()
	var errs []ErrorDetail
	for k, val := range m.All() {
		key := any(k)
		if s.KeysSchema != nil {
			o, e := v.validate(s.KeysSchema, k)
			if len(e) > 0 {
				errs = append(errs, withLoc(e, k, "[key]")...)
				continue
			}
			key = o
		}
		if s.ValuesSchema != nil {
			o, e := v.validate(s.ValuesSchema, val)
			if len(e) > 0 {
				errs = append(errs, withLoc(e, k)...)
				continue
			}
			val = o
		}
		out.Set(key.(string), val)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

func pyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		r, err := pyfmt.Repr(x)
		if err == nil {
			return r
		}
	case float64:
		return pyfmt.FloatRepr(x)
	}
	return fmt.Sprint(v)
}

// expectedRepr joins reprs as literal and enum errors word them: 'a', 'b' or 'c'.
func expectedRepr(values []any) string {
	reprs := make([]string, len(values))
	for i, e := range values {
		reprs[i] = pyRepr(e)
	}
	if len(reprs) == 1 {
		return reprs[0]
	}
	return strings.Join(reprs[:len(reprs)-1], ", ") + " or " + reprs[len(reprs)-1]
}

// jsonNum normalizes a decoded spec value (encoding/json gives float64) for comparison.
func sameValue(expected, in any) bool {
	switch e := expected.(type) {
	case string:
		s, ok := in.(string)
		return ok && s == e
	case bool:
		b, ok := in.(bool)
		return ok && b == e
	case nil:
		return in == nil
	case float64:
		switch x := in.(type) {
		case int64:
			return float64(x) == e && e == math.Trunc(e)
		case float64:
			return x == e
		}
	}
	return false
}

func (v *validator) literal(s *Schema, in any) (any, []ErrorDetail) {
	for _, e := range s.Expected {
		if sameValue(e, in) {
			v.seen(exact)
			return in, nil
		}
	}
	exp := expectedRepr(s.Expected)
	return nil, []ErrorDetail{newErr("literal_error", in, ctx("expected", exp))}
}

func (v *validator) enum(s *Schema, in any) (any, []ErrorDetail) {
	for _, m := range s.Members {
		if sameValue(m, in) {
			v.seen(lax)
			return in, nil
		}
	}
	return nil, []ErrorDetail{newErr("enum", in, ctx("expected", expectedRepr(s.Members)))}
}

func (v *validator) union(s *Schema, in any) (any, []ErrorDetail) {
	var best any
	bestExact := exactness(-1)
	var errs []ErrorDetail
	for _, c := range s.Choices {
		sub := &validator{fromAttributes: v.fromAttributes, exact: exact}
		out, e := sub.validate(c.Schema, in)
		if len(e) == 0 {
			if sub.exact == exact {
				return out, nil
			}
			if sub.exact > bestExact {
				best, bestExact = out, sub.exact
			}
			continue
		}
		label := c.Label
		if label == "" {
			label = schemaName(c.Schema)
		}
		errs = append(errs, withLoc(e, label)...)
	}
	if bestExact >= 0 {
		v.seen(bestExact)
		return best, nil
	}
	return nil, errs
}

// schemaName is a schema's validator name, used as the loc of a union member's errors.
func schemaName(s *Schema) string {
	switch s.Type {
	case "str", "int", "float", "bool", "any", "none":
		return s.Type
	case "list":
		if s.ItemsSchema == nil {
			return "list[any]"
		}
		return "list[" + schemaName(s.ItemsSchema) + "]"
	case "dict":
		k, val := "any", "any"
		if s.KeysSchema != nil {
			k = schemaName(s.KeysSchema)
		}
		if s.ValuesSchema != nil {
			val = schemaName(s.ValuesSchema)
		}
		return "dict[" + k + "," + val + "]"
	case "literal":
		reprs := make([]string, len(s.Expected))
		for i, e := range s.Expected {
			reprs[i] = pyRepr(e)
		}
		return "literal[" + strings.Join(reprs, ",") + "]"
	case "nullable":
		return "nullable[" + schemaName(s.Schema) + "]"
	case "tagged-union":
		names := make([]string, len(s.Choices))
		for i, c := range s.Choices {
			names[i] = schemaName(c.Schema)
		}
		return "tagged-union[" + strings.Join(names, ",") + "]"
	case "default":
		return schemaName(s.Schema)
	case "model":
		return s.Cls
	case "definition-ref":
		if d := definition(s.SchemaRef); d != nil {
			return schemaName(d)
		}
	}
	return s.Type
}

func (v *validator) model(s *Schema, in any) (any, []ErrorDetail) {
	m, ok := in.(*pyjson.OrderedMap)
	if !ok {
		if v.fromAttributes {
			return nil, []ErrorDetail{newErr("model_attributes_type", in, nil)}
		}
		return nil, []ErrorDetail{newErr("model_type", in, ctx("class_name", s.Cls))}
	}
	v.seen(lax)
	fields := s.Schema
	if fields != nil && fields.Type == "function-before" {
		before := functions[fields.Function.Name]
		if before == nil {
			return nil, errUnsupported("function "+fields.Function.Name, in)
		}
		checked, errs := before(fields.Function, in)
		if m, ok = checked.(*pyjson.OrderedMap); len(errs) > 0 || !ok {
			return nil, errs
		}
		fields = fields.Schema
	}
	if fields == nil || fields.Type != "model-fields" {
		return nil, errUnsupported("model "+s.Cls, in)
	}
	locByAlias := true
	if b, ok := s.Config["loc_by_alias"].(bool); ok {
		locByAlias = b
	}
	byName := false
	for _, k := range []string{"validate_by_name", "populate_by_name"} {
		if b, ok := s.Config[k].(bool); ok && b {
			byName = true
		}
	}
	out := &Model{Class: s.Cls, Fields: pyjson.NewOrderedMap()}
	if b, ok := s.Config["serialize_by_alias"].(bool); ok && b {
		for _, f := range fields.Fields {
			if f.SerializationAlias != "" {
				if out.DumpKeys == nil {
					out.DumpKeys = map[string]string{}
				}
				out.DumpKeys[f.Name] = f.SerializationAlias
			}
		}
	}
	used := map[string]bool{}
	var errs []ErrorDetail
	for _, f := range fields.Fields {
		keys, locName := fieldKeys(f, byName, locByAlias)
		var raw any
		found := false
		foundLoc := locName
		for _, k := range keys {
			if val, ok := m.Get(k); ok {
				raw, found = val, true
				used[k] = true
				if locByAlias {
					foundLoc = k
				}
				break
			}
		}
		if !found {
			def, ok, e := fieldDefault(f.Schema, in)
			if e != nil {
				errs = append(errs, withLoc(e, locName)...)
				continue
			}
			if !ok {
				errs = append(errs, withLoc([]ErrorDetail{newErr("missing", in, nil)}, locName)...)
				continue
			}
			out.Fields.Set(f.Name, def)
			continue
		}
		prev := v.field
		v.field = f.Name
		val, e := v.validate(f.Schema, raw)
		v.field = prev
		if len(e) > 0 {
			errs = append(errs, withLoc(e, foundLoc)...)
			continue
		}
		out.Fields.Set(f.Name, val)
		out.Set = append(out.Set, f.Name)
	}
	switch fields.ExtraBehavior {
	case "forbid":
		for k, val := range m.All() {
			if !used[k] {
				errs = append(errs, withLoc([]ErrorDetail{newErr("extra_forbidden", val, nil)}, k)...)
			}
		}
	case "allow":
		for k, val := range m.All() {
			if !used[k] {
				out.Fields.Set(k, val)
			}
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

func fieldKeys(f *Field, byName, locByAlias bool) ([]string, string) {
	switch a := f.ValidationAlias.(type) {
	case string:
		keys := []string{a}
		if byName && a != f.Name {
			keys = append(keys, f.Name)
		}
		loc := f.Name
		if locByAlias {
			loc = a
		}
		return keys, loc
	}
	return []string{f.Name}, f.Name
}

// fieldDefault returns the default of a model field's schema; ok is false for a required field.
func fieldDefault(s *Schema, in any) (any, bool, []ErrorDetail) {
	if s.Type != "default" {
		return nil, false, nil
	}
	if s.DefaultFactory != "" {
		switch s.DefaultFactory {
		case "builtins.list":
			return []any{}, true, nil
		case "builtins.dict":
			return pyjson.NewOrderedMap(), true, nil
		}
		if m := defaultModel(s.Schema, s.DefaultFactory, ""); m != nil {
			return m, true, nil
		}
		return nil, false, errUnsupported("default_factory "+s.DefaultFactory, in)
	}
	if s.Default == nil {
		return nil, false, nil
	}
	v, err := pyjson.Loads(s.Default)
	if err != nil {
		return nil, false, errUnsupported("default "+string(s.Default), in)
	}
	if o, ok := v.(*pyjson.OrderedMap); ok {
		if r, ok := o.Get("repr"); ok && o.Len() == 1 {
			if m := defaultModel(s.Schema, "", r.(string)); m != nil {
				return m, true, nil
			}
			return nil, false, errUnsupported("default "+string(s.Default), in)
		}
	}
	return v, true, nil
}

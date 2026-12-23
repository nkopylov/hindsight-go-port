// Package args decodes the arguments of an MCP tools/call the way the reference server does before
// the tool body runs: keys the tool's input schema does not name are dropped, a JSON string sent for
// an array or object parameter is parsed when it holds that kind of value, and the result is
// validated in pydantic's lax mode into the tool's argument struct from internal/mcp/catalog.
package args

import (
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Error is a refused argument object. The client sees it as an isError result; the text is the
// port's own (plan P5-D9, P5-DV-12).
type Error struct {
	Tool string
	Loc  string
	Msg  string
}

func (e *Error) Error() string {
	if e.Loc == "" {
		return fmt.Sprintf("1 validation error for call[%s]\n  %s", e.Tool, e.Msg)
	}
	return fmt.Sprintf("1 validation error for call[%s]\n%s\n  %s", e.Tool, e.Loc, e.Msg)
}

type kind int

const (
	kStr kind = iota + 1
	kInt
	kBool
	kStrList
	kStrMap
	kAnyMap
	kMapList
	kModel
	kScopes
)

type param struct {
	name     string
	field    int
	required bool
	nullable bool
	def      any
	kind     kind
	enum     []string
	min, max *big.Int
	trim     *big.Int
	array    bool
	object   bool
	model    *model
}

type model struct {
	typ      reflect.Type
	params   []param
	setField int
	check    func(reflect.Value) string
}

type decoder struct {
	tool   string
	typ    reflect.Type
	params []param
}

type key struct {
	mode catalog.Mode
	tool string
}

var decoders = sync.OnceValue(buildAll)

func buildAll() map[key]*decoder {
	out := map[key]*decoder{}
	for _, mode := range []catalog.Mode{catalog.Multi, catalog.Single, catalog.Knowledge} {
		for _, name := range catalog.Names {
			t, ok := catalog.Get(mode, name)
			if !ok {
				continue
			}
			typ, _ := catalog.ArgsType(name)
			out[key{mode, name}] = newDecoder(name, t.InputSchema, typ)
		}
	}
	return out
}

// Decode validates raw, the arguments object of a call to the canonical tool name on the mode's
// endpoint, and returns a pointer to the tool's catalog argument struct (*catalog.RecallArgs for
// recall). A refusal is an *Error.
func Decode(mode catalog.Mode, tool string, raw json.RawMessage) (any, error) {
	d, ok := decoders()[key{mode, tool}]
	if !ok {
		return nil, fmt.Errorf("mcp args: no tool %q on the %s endpoint", tool, mode)
	}
	v, err := d.decode(raw)
	if err != nil {
		return nil, err
	}
	return v.Interface(), nil
}

// DecodeAs is Decode for a caller that knows the struct type.
func DecodeAs[T any](mode catalog.Mode, tool string, raw json.RawMessage) (*T, error) {
	v, err := Decode(mode, tool, raw)
	if err != nil {
		return nil, err
	}
	out, ok := v.(*T)
	if !ok {
		return nil, fmt.Errorf("mcp args: %s decodes to %T", tool, v)
	}
	return out, nil
}

func newDecoder(tool string, schema json.RawMessage, typ reflect.Type) *decoder {
	s, err := pyjson.Loads(schema)
	if err != nil {
		panic(fmt.Sprintf("mcp args: %s schema: %v", tool, err))
	}
	return &decoder{tool: tool, typ: typ, params: buildParams(tool, s.(*pyjson.OrderedMap), typ)}
}

func buildParams(tool string, schema *pyjson.OrderedMap, typ reflect.Type) []param {
	fields := map[string]int{}
	for i := range typ.NumField() {
		if tag := typ.Field(i).Tag.Get("json"); tag != "" && tag != "-" {
			fields[tag] = i
		}
	}
	required := map[string]bool{}
	if r, ok := schema.Get("required"); ok {
		for _, n := range r.([]any) {
			required[n.(string)] = true
		}
	}
	props, _ := schema.Get("properties")
	var out []param
	for name, raw := range props.(*pyjson.OrderedMap).All() {
		idx, ok := fields[name]
		if !ok {
			panic(fmt.Sprintf("mcp args: %s.%s has no struct field", tool, name))
		}
		node := raw.(*pyjson.OrderedMap)
		p := param{name: name, field: idx, required: required[name]}
		p.def, _ = node.Get("default")
		p.array, p.object = coercible(node)
		body := node
		var alts []*pyjson.OrderedMap
		if variants, ok := node.Get("anyOf"); ok {
			for _, v := range variants.([]any) {
				vm := v.(*pyjson.OrderedMap)
				if t, _ := vm.Get("type"); t == "null" {
					p.nullable = true
				} else {
					body = vm
					alts = append(alts, vm)
				}
			}
		}
		if len(alts) > 1 {
			describeScopes(&p, tool, alts, typ.Field(idx).Type)
		} else {
			describe(&p, tool, body, typ.Field(idx).Type)
		}
		out = append(out, p)
	}
	return out
}

// coercible is the tolerant wrapper's test for a parameter whose JSON-string value is parsed: the
// schema's own type, else the first array or object variant of anyOf, then oneOf.
func coercible(node *pyjson.OrderedMap) (array, object bool) {
	switch t, _ := node.Get("type"); t {
	case "array":
		return true, false
	case "object":
		return false, true
	}
	var variants []any
	for _, k := range []string{"anyOf", "oneOf"} {
		if v, ok := node.Get(k); ok {
			variants = append(variants, v.([]any)...)
		}
	}
	for _, v := range variants {
		vm, ok := v.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		switch t, _ := vm.Get("type"); t {
		case "array":
			return true, false
		case "object":
			return false, true
		}
	}
	return false, false
}

func enumOf(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, s := range l {
			out = append(out, s.(string))
		}
	}
	return out
}

func describe(p *param, tool string, body *pyjson.OrderedMap, ft reflect.Type) {
	t, _ := body.Get("type")
	switch t {
	case "string":
		p.kind = kStr
		p.enum = enumOf(get(body, "enum"))
	case "integer":
		p.kind = kInt
		if m, ok := body.Get("minimum"); ok {
			p.min = big.NewInt(m.(int64))
			// A paged limit over the cap is lowered to it (trim_to), which the schema does not tell.
			if p.name == "limit" {
				p.trim = big.NewInt(1000)
				switch tool {
				case "list_operations":
					p.trim = big.NewInt(100)
				case "list_knowledge_documents":
					p.trim = big.NewInt(500)
				}
			}
		}
		if m, ok := body.Get("maximum"); ok {
			p.max = big.NewInt(m.(int64))
		}
	case "boolean":
		p.kind = kBool
	case "array":
		items := get(body, "items").(*pyjson.OrderedMap)
		switch it, _ := items.Get("type"); it {
		case "string":
			p.kind = kStrList
			p.enum = enumOf(get(items, "enum"))
		case "object":
			p.kind = kMapList
		}
	case "object":
		if props, ok := body.Get("properties"); ok && props != nil {
			p.kind = kModel
			// The wrapper reads the uninlined schema, where the model is a $ref without a type.
			p.object = false
			et := ft.Elem()
			p.model = &model{typ: et, params: buildParams(tool, body, et), setField: -1, check: checkTrigger}
			if f, ok := et.FieldByName("Set"); ok {
				p.model.setField = f.Index[0]
			}
			break
		}
		if ap, ok := get(body, "additionalProperties").(*pyjson.OrderedMap); ok {
			if at, _ := ap.Get("type"); at == "string" {
				p.kind = kStrMap
				break
			}
		}
		p.kind = kAnyMap
	}
	if p.kind == 0 {
		panic(fmt.Sprintf("mcp args: %s.%s: unsupported schema", tool, p.name))
	}
}

// describeScopes takes the one union parameter type the tools have: observation_scopes, a scope
// mode name or a list of tag lists.
func describeScopes(p *param, tool string, alts []*pyjson.OrderedMap, ft reflect.Type) {
	if len(alts) != 2 || get(alts[0], "type") != "string" || get(alts[1], "type") != "array" || ft.Kind() != reflect.Interface {
		panic(fmt.Sprintf("mcp args: %s.%s: unsupported union", tool, p.name))
	}
	p.kind = kScopes
	p.enum = enumOf(get(alts[0], "enum"))
}

// assignScopes validates a mode name into a string and a list of tag lists into [][]string.
func assignScopes(f reflect.Value, p param, v any, loc string) (string, string) {
	if s, ok := v.(string); ok {
		if !contains(p.enum, s) {
			return enumMsg(p.enum), loc
		}
		f.Set(reflect.ValueOf(s))
		return "", ""
	}
	items, ok := v.([]any)
	if !ok {
		return enumMsg(p.enum) + ", or a list of tag lists", loc
	}
	out := make([][]string, 0, len(items))
	for i, it := range items {
		inner, ok := it.([]any)
		if !ok {
			return "Input should be a valid list", fmt.Sprintf("%s.%d", loc, i)
		}
		scope := make([]string, 0, len(inner))
		for j, x := range inner {
			s, ok := x.(string)
			if !ok {
				return "Input should be a valid string", fmt.Sprintf("%s.%d.%d", loc, i, j)
			}
			scope = append(scope, s)
		}
		out = append(out, scope)
	}
	f.Set(reflect.ValueOf(out))
	return "", ""
}

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func (d *decoder) decode(raw json.RawMessage) (reflect.Value, error) {
	v, err := pyjson.Loads(raw)
	if err != nil {
		return reflect.Value{}, &Error{Tool: d.tool, Msg: "arguments are not valid JSON"}
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return reflect.Value{}, &Error{Tool: d.tool, Msg: "arguments must be a JSON object"}
	}
	out := reflect.New(d.typ)
	for _, p := range d.params {
		val, present := m.Get(p.name)
		if present {
			if val, err = coerceString(p, val); err != nil {
				return reflect.Value{}, &Error{Tool: d.tool, Loc: p.name, Msg: err.Error()}
			}
		}
		if msg, loc := assign(out.Elem().Field(p.field), p, val, present, p.name); msg != "" {
			return reflect.Value{}, &Error{Tool: d.tool, Loc: loc, Msg: msg}
		}
	}
	return out, nil
}

// coerceString parses a string sent for an array or object parameter with json.loads and keeps the
// result when it is a list or a dict respectively. A decode error leaves the string; any other
// error of json.loads (an integer over 4300 digits) fails the call.
func coerceString(p param, v any) (any, error) {
	s, ok := v.(string)
	if !ok || (!p.array && !p.object) {
		return v, nil
	}
	parsed, err := pyjson.LoadsString(s)
	if err != nil {
		if _, isDecode := err.(*pyjson.DecodeError); isDecode {
			return v, nil
		}
		return nil, err
	}
	switch parsed.(type) {
	case []any:
		if p.array {
			return parsed, nil
		}
	case *pyjson.OrderedMap:
		if p.object {
			return parsed, nil
		}
	}
	return v, nil
}

// assign validates one present or absent value into f; it returns the refusal text and location.
func assign(f reflect.Value, p param, v any, present bool, loc string) (string, string) {
	if !present {
		if p.required {
			return "Missing required argument", loc
		}
		return setDefault(f, p.def), loc
	}
	if v == nil {
		if p.nullable {
			f.Set(reflect.Zero(f.Type()))
			return "", ""
		}
		return nullMsg(p), loc
	}
	switch p.kind {
	case kStr:
		s, ok := v.(string)
		if !ok {
			return "Input should be a valid string", loc
		}
		if len(p.enum) > 0 && !contains(p.enum, s) {
			return enumMsg(p.enum), loc
		}
		setString(f, s)
	case kInt:
		n, msg := laxInt(v)
		if msg != "" {
			return msg, loc
		}
		if p.min != nil && n.Cmp(p.min) < 0 {
			return "Input should be greater than or equal to " + p.min.String(), loc
		}
		if p.max != nil && n.Cmp(p.max) > 0 {
			return "Input should be less than or equal to " + p.max.String(), loc
		}
		if p.trim != nil && n.Cmp(p.trim) > 0 {
			n = p.trim
		}
		if !n.IsInt64() {
			return "Input is outside the port's 64-bit integer range (P5-DV-12)", loc
		}
		setInt(f, int(n.Int64()))
	case kBool:
		b, msg := laxBool(v)
		if msg != "" {
			return msg, loc
		}
		setBool(f, b)
	case kStrList:
		items, ok := v.([]any)
		if !ok {
			return "Input should be a valid list", loc
		}
		out := make([]string, 0, len(items))
		for i, it := range items {
			s, ok := it.(string)
			if !ok {
				return "Input should be a valid string", fmt.Sprintf("%s.%d", loc, i)
			}
			if len(p.enum) > 0 && !contains(p.enum, s) {
				return enumMsg(p.enum), fmt.Sprintf("%s.%d", loc, i)
			}
			out = append(out, s)
		}
		f.Set(reflect.ValueOf(out))
	case kStrMap, kAnyMap:
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return "Input should be a valid dictionary", loc
		}
		if p.kind == kStrMap {
			for k, x := range m.All() {
				if _, ok := x.(string); !ok {
					return "Input should be a valid string", loc + "." + k
				}
			}
		}
		f.Set(reflect.ValueOf(m))
	case kMapList:
		items, ok := v.([]any)
		if !ok {
			return "Input should be a valid list", loc
		}
		out := make([]*pyjson.OrderedMap, 0, len(items))
		for i, it := range items {
			m, ok := it.(*pyjson.OrderedMap)
			if !ok {
				return "Input should be a valid dictionary", fmt.Sprintf("%s.%d", loc, i)
			}
			out = append(out, m)
		}
		f.Set(reflect.ValueOf(out))
	case kModel:
		return assignModel(f, p.model, v, loc)
	case kScopes:
		return assignScopes(f, p, v, loc)
	}
	return "", ""
}

func assignModel(f reflect.Value, md *model, v any, loc string) (string, string) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return "Input should be a valid dictionary or instance of " + md.typ.Name(), loc
	}
	known := map[string]bool{}
	for _, p := range md.params {
		known[p.name] = true
	}
	for _, k := range m.Keys() {
		if !known[k] {
			return "Extra inputs are not permitted", loc + "." + k
		}
	}
	out := reflect.New(md.typ)
	var set []string
	for _, p := range md.params {
		val, present := m.Get(p.name)
		if msg, l := assign(out.Elem().Field(p.field), p, val, present, loc+"."+p.name); msg != "" {
			return msg, l
		}
		if present {
			set = append(set, p.name)
		}
	}
	if md.setField >= 0 {
		out.Elem().Field(md.setField).Set(reflect.ValueOf(set))
	}
	if md.check != nil {
		if msg := md.check(out); msg != "" {
			return msg, loc
		}
	}
	f.Set(out)
	return "", ""
}

func setDefault(f reflect.Value, def any) string {
	switch d := def.(type) {
	case nil:
		f.Set(reflect.Zero(f.Type()))
	case string:
		setString(f, d)
	case int64:
		setInt(f, int(d))
	case bool:
		setBool(f, d)
	default:
		return fmt.Sprintf("unsupported default %T", def)
	}
	return ""
}

func setString(f reflect.Value, s string) {
	if f.Kind() == reflect.Pointer {
		f.Set(reflect.ValueOf(&s))
		return
	}
	f.SetString(s)
}

func setInt(f reflect.Value, n int) {
	if f.Kind() == reflect.Pointer {
		f.Set(reflect.ValueOf(&n))
		return
	}
	f.SetInt(int64(n))
}

func setBool(f reflect.Value, b bool) {
	if f.Kind() == reflect.Pointer {
		f.Set(reflect.ValueOf(&b))
		return
	}
	f.SetBool(b)
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func enumMsg(enum []string) string {
	q := make([]string, len(enum))
	for i, e := range enum {
		q[i] = "'" + e + "'"
	}
	if len(q) == 1 {
		return "Input should be " + q[0]
	}
	return "Input should be " + strings.Join(q[:len(q)-1], ", ") + " or " + q[len(q)-1]
}

func nullMsg(p param) string {
	switch p.kind {
	case kInt:
		return "Input should be a valid integer"
	case kBool:
		return "Input should be a valid boolean"
	case kStrList, kMapList:
		return "Input should be a valid list"
	case kStrMap, kAnyMap, kModel:
		return "Input should be a valid dictionary"
	case kScopes:
		return enumMsg(p.enum) + ", or a list of tag lists"
	}
	if len(p.enum) > 0 {
		return enumMsg(p.enum)
	}
	return "Input should be a valid string"
}

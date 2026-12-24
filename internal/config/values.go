package config

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"sync"
)

// Value is one field's value with its original type name (str, int, float, bool, list, dict, NoneType).
type Value struct {
	T string          `json:"t"`
	V json.RawMessage `json:"v"`
}

var (
	fieldIndexOnce sync.Once
	fieldIndex     map[string][]int // py name -> reflect index path from Config
)

func indexFields() {
	fieldIndex = map[string][]int{}
	ct := reflect.TypeFor[Config]()
	for i := range ct.NumField() {
		st := ct.Field(i).Type
		if st.Kind() != reflect.Struct {
			continue
		}
		for j := range st.NumField() {
			if tag := st.Field(j).Tag.Get("py"); tag != "" {
				fieldIndex[tag] = []int{i, j}
			}
		}
	}
}

// Lookup returns the Go value of the named field (a pointer type is nil for None).
func (c *Config) Lookup(name string) (any, bool) {
	fieldIndexOnce.Do(indexFields)
	idx, ok := fieldIndex[name]
	if !ok {
		return nil, false
	}
	return reflect.ValueOf(c).Elem().FieldByIndex(idx).Interface(), true
}

// Values renders every ported field, keyed by field name.
func (c *Config) Values() map[string]Value {
	out := make(map[string]Value, len(Fields))
	for _, f := range Fields {
		v, _ := c.Lookup(f.Name)
		out[f.Name] = render(reflect.ValueOf(v))
	}
	return out
}

func render(v reflect.Value) Value {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return Value{T: "NoneType", V: json.RawMessage("null")}
		}
		v = v.Elem()
	}
	if bp, ok := v.Interface().(BankPriority); ok {
		b, _ := bp.MarshalJSON()
		return Value{T: "dict", V: b}
	}
	if j, ok := v.Interface().(JSON); ok {
		if j == nil {
			return Value{T: "NoneType", V: json.RawMessage("null")}
		}
		return Value{T: jsonTypeName(j), V: json.RawMessage(j)}
	}
	switch v.Kind() {
	case reflect.String:
		b, _ := json.Marshal(v.String())
		return Value{T: "str", V: b}
	case reflect.Int:
		return Value{T: "int", V: json.RawMessage(strconv.FormatInt(v.Int(), 10))}
	case reflect.Float64:
		f := v.Float()
		if math.IsInf(f, 0) || math.IsNaN(f) {
			bits := strconv.FormatUint(math.Float64bits(f), 16)
			for len(bits) < 16 {
				bits = "0" + bits
			}
			return Value{T: "float", V: json.RawMessage(`{"$f64":"` + bits + `"}`)}
		}
		return Value{T: "float", V: json.RawMessage(strconv.FormatFloat(f, 'g', -1, 64))}
	case reflect.Bool:
		return Value{T: "bool", V: json.RawMessage(strconv.FormatBool(v.Bool()))}
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Struct {
			return Value{T: "list", V: renderMembers(v)}
		}
		l := v.Interface().([]string)
		if l == nil {
			l = []string{}
		}
		b, _ := json.Marshal(l)
		return Value{T: "list", V: b}
	case reflect.Struct:
		b, _ := json.Marshal(v.Interface().(LLMStrategy))
		return Value{T: "LLMStrategyConfig", V: b}
	case reflect.Map:
		b, _ := json.Marshal(v.Interface().(map[string]int))
		return Value{T: "dict", V: b}
	}
	panic("config: unsupported field kind " + v.Kind().String())
}

func renderMembers(ms reflect.Value) json.RawMessage {
	out := []map[string]json.RawMessage{}
	for i := range ms.Len() {
		v := ms.Index(i)
		o := map[string]json.RawMessage{}
		for i := range v.NumField() {
			if key := v.Type().Field(i).Tag.Get("json"); key != "-" {
				o[key] = render(v.Field(i)).V
			}
		}
		out = append(out, o)
	}
	b, _ := json.Marshal(out)
	return b
}

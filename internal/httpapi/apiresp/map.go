package apiresp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
)

// Map is a dict field with typed values: keys keep first-insertion order, and setting an existing
// key replaces its value in place. The zero value is an empty dict.
type Map[V any] struct {
	keys []string
	vals map[string]V
}

// Object is a dict[str, Any] field.
type Object = Map[Any]

func (m *Map[V]) Set(k string, v V) {
	if m.vals == nil {
		m.vals = map[string]V{}
	}
	if _, ok := m.vals[k]; !ok {
		m.keys = append(m.keys, k)
	}
	m.vals[k] = v
}

func (m Map[V]) Get(k string) (V, bool) {
	v, ok := m.vals[k]
	return v, ok
}

func (m Map[V]) Len() int { return len(m.keys) }

func (m Map[V]) Keys() []string { return slices.Clone(m.keys) }

func (m Map[V]) All() iter.Seq2[string, V] {
	return func(yield func(string, V) bool) {
		for _, k := range m.keys {
			if !yield(k, m.vals[k]) {
				return
			}
		}
	}
}

// Clone copies the keys and the top-level values.
func (m Map[V]) Clone() Map[V] {
	var c Map[V]
	for k, v := range m.All() {
		c.Set(k, v)
	}
	return c
}

func (m Map[V]) AppendJSON(b []byte) ([]byte, error) {
	b, err := m.appendMembers(append(b, '{'), false)
	if err != nil {
		return nil, err
	}
	return append(b, '}'), nil
}

// appendMembers writes the members without braces, the first one after a comma if comma is set.
func (m Map[V]) appendMembers(b []byte, comma bool) ([]byte, error) {
	for i, k := range m.keys {
		if i > 0 || comma {
			b = append(b, ',')
		}
		var err error
		if b, err = appendString(b, k); err != nil {
			return nil, err
		}
		b = append(b, ':')
		if b, err = appendValue(b, m.vals[k]); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (m *Map[V]) UnmarshalJSON(data []byte) error {
	*m = Map[V]{}
	return decodeObject(data, func(k string, raw json.RawMessage) error {
		var v V
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		m.Set(k, v)
		return nil
	})
}

// decodeObject calls f for every member of a JSON object, in order and with exact keys; null is
// an object without members.
func decodeObject(data []byte, f func(key string, raw json.RawMessage) error) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("apiresp: want an object, got %v", tok)
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		if err := f(tok.(string), raw); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func unknownKey(model, key string) error {
	return fmt.Errorf("apiresp: %s has no field %q", model, key)
}

// Package pyjson reproduces CPython 3.12 json.dumps and json.loads byte for byte.
//
// Strings may carry lone surrogates (U+D800..U+DFFF) the way Python str does: each one is stored
// as its three-byte generalized UTF-8 form (Python's "surrogatepass" encoding), so such a string
// is not valid UTF-8 (DV-12).
package pyjson

import (
	"iter"
	"slices"
)

// OrderedMap is a Python dict with string keys: iteration follows first insertion, and setting an
// existing key replaces its value in place. The zero value is ready to use.
type OrderedMap struct {
	keys []string
	vals map[string]any
}

func NewOrderedMap() *OrderedMap { return &OrderedMap{} }

func (m *OrderedMap) Set(k string, v any) {
	if m.vals == nil {
		m.vals = map[string]any{}
	}
	if _, ok := m.vals[k]; !ok {
		m.keys = append(m.keys, k)
	}
	m.vals[k] = v
}

func (m *OrderedMap) Get(k string) (any, bool) {
	v, ok := m.vals[k]
	return v, ok
}

func (m *OrderedMap) Len() int { return len(m.keys) }

func (m *OrderedMap) Keys() []string { return slices.Clone(m.keys) }

func (m *OrderedMap) All() iter.Seq2[string, any] {
	return func(yield func(string, any) bool) {
		for _, k := range m.keys {
			if !yield(k, m.vals[k]) {
				return
			}
		}
	}
}

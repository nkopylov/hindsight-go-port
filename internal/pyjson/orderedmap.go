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
	vals []any
	at   map[string]int // the position of each key, from indexFrom keys on
}

const indexFrom = 12

func NewOrderedMap() *OrderedMap { return &OrderedMap{} }

func (m *OrderedMap) find(k string) (int, bool) {
	if m.at != nil {
		i, ok := m.at[k]
		return i, ok
	}
	i := slices.Index(m.keys, k)
	return i, i >= 0
}

func (m *OrderedMap) Set(k string, v any) {
	if i, ok := m.find(k); ok {
		m.vals[i] = v
		return
	}
	m.keys, m.vals = append(m.keys, k), append(m.vals, v)
	switch {
	case m.at != nil:
		m.at[k] = len(m.keys) - 1
	case len(m.keys) == indexFrom:
		m.at = make(map[string]int, 2*indexFrom)
		for i, k := range m.keys {
			m.at[k] = i
		}
	}
}

func (m *OrderedMap) Get(k string) (any, bool) {
	if i, ok := m.find(k); ok {
		return m.vals[i], true
	}
	return nil, false
}

func (m *OrderedMap) Len() int { return len(m.keys) }

func (m *OrderedMap) Keys() []string { return slices.Clone(m.keys) }

func (m *OrderedMap) All() iter.Seq2[string, any] {
	return func(yield func(string, any) bool) {
		for i, k := range m.keys {
			if !yield(k, m.vals[i]) {
				return
			}
		}
	}
}

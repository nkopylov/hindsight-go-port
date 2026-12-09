package config

import (
	"encoding/json"
	"strconv"
)

// BankPattern is one entry of the consolidation bank priority map.
type BankPattern struct {
	Pattern  string
	Priority int
}

// BankPriority is the consolidation bank priority map in env order; a repeated pattern keeps its
// first position and takes the last priority, as a Python dict does.
type BankPriority []BankPattern

func (b BankPriority) set(pattern string, priority int) BankPriority {
	for i := range b {
		if b[i].Pattern == pattern {
			b[i].Priority = priority
			return b
		}
	}
	return append(b, BankPattern{pattern, priority})
}

// MarshalJSON renders the map as a JSON object in entry order.
func (b BankPriority) MarshalJSON() ([]byte, error) {
	out := []byte{'{'}
	for i, e := range b {
		if i > 0 {
			out = append(out, ',')
		}
		k, err := json.Marshal(e.Pattern)
		if err != nil {
			return nil, err
		}
		out = append(append(append(out, k...), ':'), strconv.Itoa(e.Priority)...)
	}
	return append(out, '}'), nil
}

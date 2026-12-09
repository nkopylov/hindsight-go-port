package fold

import (
	"fmt"
	"math/rand/v2"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

var pieces = []string{"a", "word ", "Alice met Bob. ", "Привет, мир. ", "東京", "🧠", "\n", "  ", "42", `{"a": 1}`, "ü"}

func genText(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(40) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

func genItem(r *rand.Rand) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	if r.IntN(15) != 0 {
		m.Set("content", genText(r))
	}
	switch r.IntN(10) {
	case 0:
	case 1:
		m.Set("update_mode", "replace")
	case 2:
		m.Set("update_mode", nil)
	default:
		m.Set("update_mode", "append")
	}
	if r.IntN(2) == 0 {
		m.Set("document_id", "doc")
	}
	return m
}

var optStrings = []any{nil, nil, "x", "y"}

var tagSets = []any{nil, []any{}, []any{"a"}, []any{"a", "b"}, []any{"b", "a"}, []any{"b", "a", "a"}, []any{"Тег", "z"}}

func genMember(r *rand.Rand, id string, like *pyjson.OrderedMap) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("operation_id", id)
	contents := make([]any, r.IntN(4))
	for i := range contents {
		contents[i] = genItem(r)
	}
	m.Set("contents", contents)
	for _, k := range []string{"tenant_id", "api_key_id", "strategy"} {
		if v, ok := like.Get(k); ok && r.IntN(6) != 0 {
			m.Set(k, v)
		} else if r.IntN(2) == 0 {
			m.Set(k, optStrings[r.IntN(len(optStrings))])
		}
	}
	if v, ok := like.Get("document_tags"); ok && r.IntN(6) != 0 {
		m.Set("document_tags", v)
	} else if r.IntN(2) == 0 {
		m.Set("document_tags", tagSets[r.IntN(len(tagSets))])
	}
	if r.IntN(12) == 0 {
		m.Set("has_file_metadata", true)
	}
	return m
}

func genFoldArgs(r *rand.Rand) *pyjson.OrderedMap {
	primary := genMember(r, "p0", pyjson.NewOrderedMap())
	peers := make([]any, r.IntN(20))
	for i := range peers {
		peers[i] = genMember(r, fmt.Sprintf("op%02d", i), primary)
	}
	a := pyjson.NewOrderedMap()
	a.Set("primary", primary)
	a.Set("peers", peers)
	a.Set("max_peers", []int{0, 1, 2, 4, 8, 16, -1, 3}[r.IntN(8)])
	a.Set("token_budget", []int{0, 5, 30, 100, 400, 10000, -1}[r.IntN(7)])
	return a
}

func count(s string) int {
	enc, err := tokenizer.Get(tokenizer.Default)
	if err != nil {
		panic(err)
	}
	return enc.Count(s)
}

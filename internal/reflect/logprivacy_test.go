package reflect

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// The completion log names a tool query by its length, not the user's words (upstream #7428).
func TestSummarizeInputCarriesQueryLength(t *testing.T) {
	args := func(kv ...any) *pyjson.OrderedMap {
		m := pyjson.NewOrderedMap()
		for i := 0; i < len(kv); i += 2 {
			m.Set(kv[i].(string), kv[i+1])
		}
		return m
	}
	for _, c := range []struct {
		name string
		args *pyjson.OrderedMap
		want string
	}{
		{"search_mental_models", args("query", "knee pain"), "(query_length=9, max_results=5)"},
		{"search_observations", args("query", "Ⅰ knee pain question"), "(query_length=20, max_tokens=5000)"},
		{"search_observations", args(), "(query_length=0, max_tokens=5000)"},
		{"recall", args("query", int64(7)), "(query_length=1, max_tokens=2048, max_chunk_tokens=1000)"},
	} {
		if got := summarizeInput(c.name, c.args, ShippedToolLimits, 40000); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

package configresolver

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestValidateAcceptsAnyLabelKey(t *testing.T) {
	r := &Resolver{}
	for _, labels := range []string{
		`[{"key": "_mood", "type": "value", "values": [{"value": "good"}]}]`,
		`[{"key": "model_config", "type": "text"}]`,
		`[{"key": "person", "type": "map", "fields": {"_age": {"type": "text"}}}]`,
		`{"attributes": [{"key": "ok", "type": "text"}, {"key": "model_validate", "type": "multi-text"}]}`,
	} {
		v, err := pyjson.LoadsString(`{"entity_labels": ` + labels + `}`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.Validate(t.Context(), "b", v.(*pyjson.OrderedMap), pyjson.NewOrderedMap()); err != nil {
			t.Errorf("%s: %v", labels, err)
		}
	}
}

package configresolver

import (
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestValidateEntityLabelNames(t *testing.T) {
	r := &Resolver{}
	for labels, want := range map[string]string{
		`[{"key": "mood", "type": "value", "values": [{"value": "good"}]}]`:                                "",
		`[{"key": "_mood", "type": "value", "values": [{"value": "good"}]}]`:                               "'_mood'",
		`[{"key": "model_config", "type": "text"}]`:                                                        "'model_config'",
		`[{"key": "model_dump", "type": "text"}]`:                                                          "'model_dump'",
		`[{"key": "person", "type": "map", "fields": [{"name": "_age", "type": "text"}]}]`:                 "'_age'",
		`{"attributes": [{"key": "ok", "type": "text"}, {"key": "model_validate", "type": "multi-text"}]}`: "'model_validate'",
	} {
		v, err := pyjson.LoadsString(`{"entity_labels": ` + labels + `}`)
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.Validate(t.Context(), "b", v.(*pyjson.OrderedMap), pyjson.NewOrderedMap())
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", labels, err)
		case want != "" && (err == nil || !strings.HasPrefix(err.Error(), "Invalid entity_labels format: ") || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: error %v, want one that names %s", labels, err, want)
		}
	}
}

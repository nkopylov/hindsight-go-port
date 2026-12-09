package binding

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func recallRequestSchema(t *testing.T) *Schema {
	t.Helper()
	load()
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	for _, rs := range spec.Routes {
		if rs.Path != "/v1/default/banks/{bank_id}/memories/recall" {
			continue
		}
		for _, p := range rs.Dependant.Body {
			s := p.Schema
			for s != nil && s.Type != "model" {
				if s.Type == "definition-ref" {
					s = definition(s.SchemaRef)
				} else {
					s = s.Schema
				}
			}
			if s != nil {
				return s
			}
		}
	}
	t.Fatal("no recall request model in the spec")
	return nil
}

func TestModelDefaultsRecallInclude(t *testing.T) {
	s := recallRequestSchema(t)
	for _, tc := range []struct {
		body     string
		entities bool
		chunks   bool
		set      []string
	}{
		{`{"query": "q"}`, true, false, nil},
		{`{"query": "q", "include": {"chunks": {}}}`, true, true, []string{"chunks"}},
		{`{"query": "q", "include": {"entities": null}}`, false, false, []string{"entities"}},
	} {
		in, err := pyjson.LoadsString(tc.body)
		if err != nil {
			t.Fatal(err)
		}
		v, errs := (&validator{}).model(s, in)
		if len(errs) > 0 {
			t.Fatalf("%s: %+v", tc.body, errs)
		}
		inc, _ := v.(*Model).Fields.Get("include")
		im, ok := inc.(*Model)
		if !ok {
			t.Fatalf("%s: include is %T", tc.body, inc)
		}
		ent, _ := im.Fields.Get("entities")
		em, isModel := ent.(*Model)
		if isModel != tc.entities {
			t.Errorf("%s: entities %v", tc.body, ent)
		}
		if isModel {
			if n, _ := em.Fields.Get("max_tokens"); n != int64(500) || len(em.Set) != 0 {
				t.Errorf("%s: entities default %v set %v", tc.body, n, em.Set)
			}
		}
		ch, _ := im.Fields.Get("chunks")
		if _, ok := ch.(*Model); ok != tc.chunks {
			t.Errorf("%s: chunks %v", tc.body, ch)
		}
		if len(im.Set) != len(tc.set) || (len(tc.set) > 0 && im.Set[0] != tc.set[0]) {
			t.Errorf("%s: include fields set %v, want %v", tc.body, im.Set, tc.set)
		}
	}
	if defaultModel(s, "", "IncludeOptions(entities=None)") != nil {
		t.Error("a repr that differs from the field defaults built a model")
	}
}

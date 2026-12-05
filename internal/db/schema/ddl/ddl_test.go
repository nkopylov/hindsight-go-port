package ddl

import (
	"strings"
	"testing"
)

func render(t *testing.T, f func(Params) (string, error), p Params) string {
	t.Helper()
	s, err := f(p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestQuotedSchemaAndVariants(t *testing.T) {
	p := Params{Schema: `"Tenant B"`, Dim: 768}
	obj := render(t, Objects, p)
	if strings.Contains(obj, "invalidated_mu_document_fkey") {
		t.Error("DocFK=false still adds the FK")
	}
	if !strings.Contains(render(t, Objects, Params{Schema: "s", Dim: 768, DocFK: true}), "invalidated_mu_document_fkey") {
		t.Error("DocFK=true lacks the FK")
	}
	for _, s := range []string{`"Tenant B".memory_units`, "public.vector(768)", "idx_mental_models_embedding_hnsw ON"} {
		if !strings.Contains(obj, s) {
			t.Errorf("missing %q", s)
		}
	}
	if strings.Contains(obj, "{{") || strings.Contains(obj, "<no value>") {
		t.Error("unrendered template text")
	}
	if !strings.Contains(render(t, Objects, Params{Schema: "s", Dim: 384}), "idx_mental_models_embedding ON") {
		t.Error("dim 384 must keep the migration's index name")
	}
	if !strings.Contains(render(t, Routines, p), `CREATE FUNCTION "Tenant B".banks_needing_consolidation()`) {
		t.Error("routines not in the given schema")
	}
}

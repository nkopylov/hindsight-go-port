package handlers

import (
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
)

func TestAuditedRoutesExist(t *testing.T) {
	for key := range auditedRoutes {
		method, path, _ := strings.Cut(key, " ")
		found := false
		for _, r := range httpapi.Routes {
			if r.Path == path && slices.Contains(r.Methods, method) {
				found = true
			}
		}
		if !found {
			t.Errorf("audited route %q is not in the route table", key)
		}
	}
	for key := range auditResponseFieldNames {
		if _, ok := auditedRoutes[key]; !ok {
			t.Errorf("%q has response field names but is not audited", key)
		}
	}
}

func TestResponseByFieldName(t *testing.T) {
	got := string(responseByFieldName([]byte(`{"success":true,"async":true,"usage":null}`), map[string]string{"async": "is_async"}))
	if got != `{"success": true, "is_async": true, "usage": null}` {
		t.Errorf("got %s", got)
	}
	if got := string(responseByFieldName([]byte(`[1]`), map[string]string{"async": "is_async"})); got != `[1]` {
		t.Errorf("non-object: %s", got)
	}
}

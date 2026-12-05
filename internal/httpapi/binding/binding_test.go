package binding_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apireq"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
)

func TestDecodeModelAppliesDefaults(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"content": "x"}`, true},
		{`{"content": "x", "update_disposition": "off"}`, false},
	} {
		var got apireq.AddBackgroundRequest
		h, err := binding.Handle(96, binding.Options{}, func(w http.ResponseWriter, _ *http.Request, b *binding.Bound) {
			if err := b.DecodeModel("request", &got); err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusNoContent)
		})
		if err != nil {
			t.Fatal(err)
		}
		rt, err := router.New(httpapi.Routes, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := rt.Handle("POST", "/v1/default/banks/{bank_id}/background", h); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/v1/default/banks/b/background", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s: %d %s", tc.body, rec.Code, rec.Body)
		}
		if got.Content != "x" || got.UpdateDisposition == nil || *got.UpdateDisposition != tc.want {
			t.Errorf("%s: decoded %+v", tc.body, got)
		}
	}
}

package binding_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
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
		h, err := binding.Handle(108, binding.Options{}, func(w http.ResponseWriter, _ *http.Request, b *binding.Bound) {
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

func TestIntegerTimestampBeyondInt64(t *testing.T) {
	const path = "/v1/default/banks/{bank_id}/memories/dry-run-extract"
	idx := slices.IndexFunc(httpapi.Routes, func(r httpapi.Route) bool { return r.Path == path })
	h, err := binding.Handle(idx, binding.Options{}, func(http.ResponseWriter, *http.Request, *binding.Bound) { t.Error("accepted") })
	if err != nil {
		t.Fatal(err)
	}
	rt, err := router.New(httpapi.Routes, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Handle("POST", path, h); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]string{"123456789012345678901234567890": "dates after 9999", "-123456789012345678901234567890": "dates before 0000"} {
		req := httptest.NewRequest("POST", "/v1/default/banks/b/memories/dry-run-extract", strings.NewReader(`{"content": "x", "timestamp": `+n+`}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		if b := rec.Body.String(); rec.Code != 422 || !strings.Contains(b, `"type":"datetime_parsing"`) || !strings.Contains(b, want) {
			t.Errorf("%s: %d %s", n, rec.Code, b)
		}
	}
}

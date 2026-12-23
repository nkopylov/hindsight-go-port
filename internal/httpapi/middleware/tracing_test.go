package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/otlprecv"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

const (
	callerTrace = "0af7651916cd43dd8448eb211c80319c"
	callerSpan  = "b7ad6b7169203331"
)

// traceRequests sends the requests through Tracing and returns the trace id each handler saw and the spans.
func traceRequests(t *testing.T, label string, status int, reqs ...*http.Request) ([]string, []otlprecv.Span) {
	t.Helper()
	finish := otlprecv.On(t, nil)
	var seen []string
	h := Tracing(func(*http.Request) string { return label }, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, tracing.TraceID(r.Context()))
		w.WriteHeader(status)
	}))
	for _, r := range reqs {
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	return seen, finish()
}

func request(method, target string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set("Traceparent", "00-"+callerTrace+"-"+callerSpan+"-01")
	return r
}

func TestTracingContinuesTheCallersTrace(t *testing.T) {
	alone := httptest.NewRequest("GET", "/version", nil)
	seen, spans := traceRequests(t, "/version", 200, request("GET", "/version"), alone, request("GET", "/health"), request("GET", "/metrics"))
	if seen[0] != callerTrace || seen[1] == callerTrace || seen[1] == "" || seen[2] != "" || seen[3] != "" {
		t.Errorf("traces %q", seen)
	}
	if len(spans) != 2 || spans[0].ParentID != callerSpan || spans[1].ParentID != "" || spans[0].Name != "GET /version" || spans[0].Kind != 2 {
		t.Errorf("%+v", spans)
	}
}

func TestTracingNamesOperations(t *testing.T) {
	for _, c := range []struct{ method, path, route, name, operation string }{
		{"POST", "/memories/recall", "/memories/recall", "hindsight.recall", "recall"},
		{"POST", "/memories", "/memories", "hindsight.retain", "retain"},
		{"POST", "/reflect", "/reflect", "hindsight.reflect", "reflect"},
		{"POST", "/memories/dry-run-extract", "/memories/dry-run-extract", "hindsight.dry_run_extract", "dry_run_extract"},
		{"POST", "/files/retain", "/files/retain", "hindsight.file_convert_retain", "file_convert_retain"},
		{"GET", "", "", "GET /v1/default/banks/{bank_id}", ""},
	} {
		route := "/v1/default/banks/{bank_id}" + c.route
		_, spans := traceRequests(t, route, 200, request(c.method, "/v1/default/banks/bank-a"+c.path))
		s := spans[0]
		var operation, bank any
		if c.operation != "" {
			operation, bank = c.operation, "bank-a"
		}
		if s.Name != c.name || s.Attrs["hindsight.operation"] != operation || s.Attrs["hindsight.bank_id"] != bank ||
			s.Attrs["http.route"] != route || s.Attrs["http.method"] != c.method || s.Attrs["http.status_code"] != int64(200) {
			t.Errorf("%s %s: %s %v", c.method, c.path, s.Name, s.Attrs)
		}
	}
}

func TestTracingStatus(t *testing.T) {
	for status, want := range map[int]uint64{200: 0, 404: 0, 500: 2, 503: 2} {
		_, spans := traceRequests(t, "/version", status, request("GET", "/version"))
		if spans[0].StatusCode != want || spans[0].Attrs["http.status_code"] != int64(status) {
			t.Errorf("%d: %+v", status, spans[0])
		}
	}
}

func TestRedactQuery(t *testing.T) {
	for in, want := range map[string]string{
		"a=b c&d=":                    "a=b c&d=",
		"sig=secret&a=b c&a=2&empty=": "sig=REDACTED&a=b+c&a=2",
		"x=1&Signature=s&Signature=t": "x=1&Signature=REDACTED",
		"signature=kept":              "signature=kept",
	} {
		if got := redactQuery(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

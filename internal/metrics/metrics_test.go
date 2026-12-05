package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPRequestsAreExposed(t *testing.T) {
	r := New()
	end := r.Begin("GET", "/v1/default/banks/{bank_id}")
	end(404)
	r.Begin("POST", "unmatched")(500)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if ct := w.Header().Get("Content-Type"); ct != ContentType {
		t.Fatalf("content type %q", ct)
	}
	body := w.Body.String()
	for _, want := range []string{
		`hindsight_http_requests_total{endpoint="/v1/default/banks/{bank_id}",method="GET",status_class="4xx",status_code="404"} 1`,
		`hindsight_http_requests_total{endpoint="unmatched",method="POST",status_class="5xx",status_code="500"} 1`,
		`hindsight_http_duration_seconds_bucket{endpoint="/v1/default/banks/{bank_id}",method="GET",status_class="4xx",status_code="404",le="0.005"}`,
		`hindsight_http_requests_in_progress{endpoint="/v1/default/banks/{bank_id}",method="GET"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in\n%s", want, body)
		}
	}
}

func TestInProgress(t *testing.T) {
	r := New()
	end := r.Begin("GET", "/health")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), `hindsight_http_requests_in_progress{endpoint="/health",method="GET"} 1`) {
		t.Fatalf("in-progress gauge not raised:\n%s", w.Body.String())
	}
	end(200)
}

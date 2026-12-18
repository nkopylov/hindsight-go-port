package rerank

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Ported from test_tei_cross_encoder.py (batch splitting, backpressure): batches run in parallel
// under TEI_MAX_CONCURRENT, and each score lands on its pair.
func TestTEIBatchesUnderTheCap(t *testing.T) {
	var inFlight, peak, requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/info" {
			_, _ = io.WriteString(w, `{"model_id": "m"}`)
			return
		}
		requests.Add(1)
		n := inFlight.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		var body struct {
			Query string   `json:"query"`
			Texts []string `json:"texts"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		out := "["
		for i := range body.Texts {
			if i > 0 {
				out += ", "
			}
			// The score of text "d<k>" is k: the answer is in reverse order, as TEI sorts by score.
			var k int
			_, _ = fmt.Sscanf(body.Texts[len(body.Texts)-1-i], "d%d", &k)
			out += fmt.Sprintf(`{"index": %d, "score": %d}`, len(body.Texts)-1-i, k)
		}
		_, _ = io.WriteString(w, out+"]")
	}))
	defer srv.Close()
	m := newTEI(srv.URL, 5, 2, 2)
	var pairs [][2]string
	for k := range 11 {
		pairs = append(pairs, [2]string{fmt.Sprintf("q%d", k%2), fmt.Sprintf("d%d", k)})
	}
	scores, err := m.Predict(context.Background(), pairs)
	if err != nil {
		t.Fatal(err)
	}
	for k, s := range scores {
		if s != float64(k) {
			t.Fatalf("scores %v", scores)
		}
	}
	if requests.Load() != 6 || peak.Load() > 2 || peak.Load() < 2 {
		t.Errorf("%d requests, peak %d in flight; want 6 requests, 2 at once", requests.Load(), peak.Load())
	}
}

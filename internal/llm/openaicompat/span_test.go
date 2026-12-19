package openaicompat

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// test_provider_span_parity.py::test_every_retry_leaves_a_span: each retried attempt (429, 5xx,
// any other retried status, an unparsable reply, a transport failure, an empty reply) leaves a
// trace record with its error and the usage of the reply it got, before the success record.
func TestEveryRetryLeavesARecord(t *testing.T) {
	ok := reply{content: text(`{"a": 1}`), finish: "stop"}
	for _, c := range []struct {
		name  string
		first reply
		class string
		input int64
	}{
		{"429", reply{status: 429, body: errJSON("slow down")}, "RateLimitError", 0},
		{"502", reply{status: 502, body: "bad gateway"}, "InternalServerError", 0},
		{"400", reply{status: 400, body: errJSON("bad")}, "BadRequestError", 0},
		{"unparsable", reply{content: text("not json at all"), finish: "stop"}, "JSONDecodeError", 7},
		{"connection", reply{fail: "conn"}, "APIConnectionError", 0},
		{"empty", reply{content: text(""), finish: "stop"}, "ProviderResponseError", 7},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, _, _, tr := newScripted(t, c.first, ok)
			if _, err := l.Call(context.Background(), params(fmtOnly{})); err != nil {
				t.Fatal(err)
			}
			if len(tr.records) != 2 {
				t.Fatalf("%d records, want the retried attempt and the success", len(tr.records))
			}
			r := tr.records[0]
			if llm.PyClassOf(r.Err) != c.class || r.Usage.InputTokens != c.input || r.Messages[0].Content != "hi json" {
				t.Errorf("retried record: error %v (%s), usage %+v", r.Err, llm.PyClassOf(r.Err), r.Usage)
			}
			if tr.records[1].Err != nil {
				t.Errorf("success record %+v", tr.records[1])
			}
		})
	}
}

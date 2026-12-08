package dump

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

const recallEP = "POST /v1/default/banks/alpha/memories/recall"

func TestNormalizeResponse(t *testing.T) {
	cfg := repoConfig(t)
	labels := map[string]string{
		"7d3c1f6e-0b2a-4c3d-9e8f-0123456789ab": "MU1",
		"11111111-2222-3333-4444-555555555555": "DOC1",
	}
	body := `{"results":[{"id":"7D3C1F6E-0B2A-4C3D-9E8F-0123456789AB","document_id":"retain_11111111-2222-3333-4444-555555555555",
		"mentioned_at":"2026-03-01T09:00:01.5+00:00","source_fact_ids":["99999999-0000-0000-0000-000000000001"],
		"scores":{"final":0.5}}],
		"trace":{"duration_ms":12,"recall_id":"99999999-0000-0000-0000-000000000001","other":"aaaaaaaa-0000-0000-0000-000000000002"}}`
	v, err := NormalizeResponse([]byte(body), labels, testT0, cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := jcs.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	// unknown ids are numbered in canonical key order: "results" before "trace", "other" before "recall_id"
	want := `{"results":[{"document_id":"retain_DOC1","id":"MU1","mentioned_at":"T0+1.500000","scores":{"final":0.5},` +
		`"source_fact_ids":["U?1"]}],"trace":{"other":"U?2","recall_id":"U?1"}}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func norm(t *testing.T, body string) any {
	t.Helper()
	v, err := NormalizeResponse([]byte(body), nil, testT0, repoConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func compare(t *testing.T, endpoint, a, b string) string {
	t.Helper()
	return strings.Join(CompareResponses(endpoint, norm(t, a), norm(t, b), repoConfig(t)), "\n")
}

func recall(items ...string) string { return `{"results":[` + strings.Join(items, ",") + `]}` }

func fact(id string, final float64) string {
	return `{"id":"` + id + `","text":"t","scores":{"final":` + jcsNum(final) + `,"semantic":0.5}}`
}

func jcsNum(f float64) string {
	s, err := jcs.FormatNumber(f)
	if err != nil {
		panic(err)
	}
	return s
}

func TestCompareResponsesScore(t *testing.T) {
	a := recall(fact("MU1", 0.9), fact("MU2", 0.5), fact("MU3", 0.5), fact("MU4", 0.1))
	cases := []struct {
		name, b string
		want    string // substring of the diff; "" = equal
	}{
		{"same", a, ""},
		{"tie group swapped", recall(fact("MU1", 0.9), fact("MU3", 0.5), fact("MU2", 0.5), fact("MU4", 0.1)), ""},
		{"tie within 1e-12", recall(fact("MU1", 0.9), fact("MU3", 0.5+1e-13), fact("MU2", 0.5), fact("MU4", 0.1)), ""},
		{"score within 1e-9", recall(fact("MU1", 0.9+5e-10), fact("MU2", 0.5), fact("MU3", 0.5), fact("MU4", 0.1)), ""},
		{"score beyond 1e-9", recall(fact("MU1", 0.9+5e-9), fact("MU2", 0.5), fact("MU3", 0.5), fact("MU4", 0.1)), "$.results[0].scores.final"},
		{"non-tie swapped", recall(fact("MU1", 0.9), fact("MU2", 0.5), fact("MU4", 0.1), fact("MU3", 0.5)), "$.results"},
		{"other label", recall(fact("MU1", 0.9), fact("MU2", 0.5), fact("MU5", 0.5), fact("MU4", 0.1)), "tie group differs"},
		{"length", recall(fact("MU1", 0.9), fact("MU2", 0.5), fact("MU3", 0.5)), "4 items in A, 3 in B"},
		{"text exact", strings.Replace(a, `"text":"t"`, `"text":"T"`, 1), `$.results[0].text: A "t", B "T"`},
		{"outside list exact", strings.TrimSuffix(a, "}") + `,"source_facts_truncated":false}`, "$.source_facts_truncated: A (absent)"},
	}
	for _, c := range cases {
		d := compare(t, recallEP, a, c.b)
		if c.want == "" && d != "" || c.want != "" && !strings.Contains(d, c.want) {
			t.Errorf("%s: diff %q, want %q", c.name, d, c.want)
		}
	}
	// without the rule (another endpoint) every list is exact: the tie swap is a difference
	if d := compare(t, "POST /v1/default/banks/alpha/reflect", a, cases[1].b); d == "" {
		t.Error("rule applied to another endpoint")
	}
}

func TestCompareResponsesUnchecked(t *testing.T) {
	const s21a = "POST /v1/default/banks/s21a-huge/memories/recall"
	a := recall(fact("MU1", 0.9), fact("MU2", 0.5))
	other := recall(fact("MU7", 0.8), fact("MU2", 0.4))
	if d := compare(t, s21a, a, other); d != "" {
		t.Errorf("unchecked list: want only the length compared, got %s", d)
	}
	if d := compare(t, s21a, a, recall(fact("MU1", 0.9))); !strings.Contains(d, "2 items in A, 1 in B") {
		t.Errorf("unchecked list, other length: got %q", d)
	}
	if d := compare(t, recallEP, a, other); d == "" {
		t.Error("another bank's recall must stay under the score rule")
	}
}

func TestCompareResponsesTime(t *testing.T) {
	ep := "GET /v1/default/banks/alpha/operations?limit=20"
	op := func(id, at string) string {
		return `{"id":"` + id + `","task_type":"retain","created_at":"` + at + `"}`
	}
	ops := func(items ...string) string { return `{"operations":[` + strings.Join(items, ",") + `],"total":3}` }
	a := ops(op("OP3", "2026-03-01T09:00:02Z"), op("OP1", "2026-03-01T09:00:01Z"), op("OP2", "2026-03-01T09:00:01Z"))
	if d := compare(t, ep, a, ops(op("OP3", "2026-03-01T09:00:02Z"), op("OP2", "2026-03-01T09:00:01Z"), op("OP1", "2026-03-01T09:00:01Z"))); d != "" {
		t.Errorf("equal-time run swapped: %s", d)
	}
	if d := compare(t, ep, a, ops(op("OP1", "2026-03-01T09:00:01Z"), op("OP3", "2026-03-01T09:00:02Z"), op("OP2", "2026-03-01T09:00:01Z"))); d == "" {
		t.Error("time order change not reported")
	}
	if d := compare(t, ep, a, ops(op("OP3", "2026-03-01T09:00:02Z"), op("OP1", "2026-03-01T09:00:01Z"), op("OP2", "2026-03-01T09:00:03Z"))); d == "" {
		t.Error("time change not reported")
	}
}

func TestMatchEndpoint(t *testing.T) {
	tmpl := "GET /v1/default/banks/{bank_id}/documents"
	for ep, want := range map[string]bool{
		"GET /v1/default/banks/b1/documents":          true,
		"get /v1/default/banks/b1/documents?limit=5":  true,
		"POST /v1/default/banks/b1/documents":         false,
		"GET /v1/default/banks//documents":            false,
		"GET /v1/default/banks/b1/documents/d1":       false,
		"GET /v1/default/banks/b1/documents/d1/chunk": false,
	} {
		if got := matchEndpoint(tmpl, ep); got != want {
			t.Errorf("%s: %v, want %v", ep, got, want)
		}
	}
}

func TestCompareResponsesTraceback(t *testing.T) {
	const ep = "GET /v1/default/banks/alpha/operations"
	op := func(msg string) string {
		b, _ := json.Marshal(msg)
		return `{"operations":[{"id":"OP1","created_at":"T0","error_message":` + string(b) + `},` +
			`{"id":"OP2","created_at":"T0","error_message":null}]}`
	}
	py := op("ProviderAuthError: rejected\n\nTraceback:\nTraceback (most recent call last):\n  File \"/x.py\", line 1, in f\n")
	cases := []struct {
		name, b string
		want    string
	}{
		{"other traceback", op("ProviderAuthError: rejected\n\nTraceback:\nTraceback (most recent call last):\nProviderAuthError: rejected\n"), ""},
		{"no traceback", op("ProviderAuthError: rejected"), ""},
		{"other message", op("ProviderAuthError: refused\n\nTraceback:\n"), "tie group differs"},
		{"other class", op("RuntimeError: rejected\n\nTraceback:\n"), "tie group differs"},
	}
	for _, c := range cases {
		if d := compare(t, ep, py, c.b); c.want == "" && d != "" || c.want != "" && !strings.Contains(d, c.want) {
			t.Errorf("%s: diff %q, want %q", c.name, d, c.want)
		}
	}
	if d := compare(t, ep, `{"x":{"error_message":"a\n\nTraceback:\n1"}}`, `{"x":{"error_message":"a\n\nTraceback:\n2"}}`); d != "" {
		t.Errorf("outside a list rule: %q", d)
	}
	if d := compare(t, ep, `{"x":{"error_message":"a"}}`, `{"x":{"error_message":"b"}}`); d == "" {
		t.Error("different messages compared equal")
	}
}

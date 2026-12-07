package httpdiff

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeAnswer struct {
	status int
	ctype  string
	body   string
	header map[string]string
}

func fakeServer(t *testing.T, answers map[string]fakeAnswer) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := answers[r.Method+" "+r.URL.RequestURI()]
		if !ok {
			w.WriteHeader(599)
			return
		}
		for k, v := range a.header {
			w.Header().Set(k, strings.ReplaceAll(v, "{self}", "http://"+r.Host))
		}
		w.Header().Set("Content-Type", a.ctype)
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
	t.Cleanup(s.Close)
	return s
}

const jsonCT = "application/json"

func good() map[string]fakeAnswer {
	return map[string]fakeAnswer{
		"GET /v1/default/banks/b1": {200, jsonCT,
			`{"bank_id":"b1","internal_id":"0b4c6a2e-1111-4a5b-9c3d-000000000001","created_at":"2026-03-01T09:00:00Z","score":0.1,"n":1}`, nil},
		"GET /v1/default/banks/b1/operations": {200, jsonCT,
			`{"operations":[{"id":"aaaaaaaa-0000-4000-8000-000000000001","task_type":"x"},{"id":"aaaaaaaa-0000-4000-8000-000000000002","task_type":"y"}],"total":2}`, nil},
		"GET /v1/default/banks/b1/stats": {200, jsonCT, `{"links_by_link_type":{"semantic":1,"temporal":2}}`, nil},
		"GET /boom":                      {500, "text/plain", "Internal Server Error", nil},
		"GET /docs":                      {200, "text/html", "<html>a</html>", nil},
		"GET /v1/default/banks/":         {307, jsonCT, ``, map[string]string{"Location": "{self}/v1/default/banks"}},
		"GET /bad?limit=x":               {422, jsonCT, `{"detail":[{"type":"int_parsing","loc":["query","limit"],"msg":"Input should be a valid integer","input":"x"}]}`, nil},
		"GET /health":                    {200, jsonCT, `{"status":"healthy","db_acquire_ms":1.5}`, nil},
		"GET /denied":                    {401, jsonCT, `{"detail":"Authentication failed: Invalid API key"}`, nil},
	}
}

func entries(t *testing.T, lines ...string) []*Entry {
	t.Helper()
	f := filepath.Join(t.TempDir(), "c.jsonl")
	if err := os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	es, err := LoadCorpus(f)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

var corpus = []string{
	`{"id":"bank","method":"GET","path":"/v1/default/banks/b1"}`,
	`{"id":"ops","method":"GET","path":"/v1/default/banks/b1/operations"}`,
	`{"id":"stats","method":"GET","path":"/v1/default/banks/b1/stats"}`,
	`{"id":"boom","method":"GET","path":"/boom"}`,
	`{"id":"docs","method":"GET","path":"/docs"}`,
	`{"id":"slash","method":"GET","path":"/v1/default/banks/"}`,
	`{"id":"bad","method":"GET","path":"/bad?limit=x"}`,
	`{"id":"health","method":"GET","path":"/health","ignore":["db_*_ms"]}`,
	`{"id":"denied","method":"GET","path":"/denied"}`,
}

var rules = []Rule{
	{Method: "GET", Path: "/v1/default/banks/{bank_id}/operations", JSONPath: "operations", Kind: KindMultiset},
	{Method: "GET", Path: "/v1/default/banks/{bank_id}/stats", JSONPath: "links_by_link_type", Kind: KindKeys},
}

func run(t *testing.T, a, b map[string]fakeAnswer) *Report {
	t.Helper()
	sa, sb := fakeServer(t, a), fakeServer(t, b)
	cfg := &Config{A: &Side{Name: "A", BaseURL: sa.URL}, B: &Side{Name: "B", BaseURL: sb.URL},
		Entries: entries(t, corpus...), Rules: rules, T0: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestEqualServersGiveEmptyReport(t *testing.T) {
	b := good()
	// other ids, a server error with another text, unstable list and key order, an ignored key
	b["GET /v1/default/banks/b1"] = fakeAnswer{200, jsonCT,
		`{"bank_id":"b1","internal_id":"ffffffff-2222-4a5b-9c3d-000000000009","created_at":"2026-03-01T09:00:00Z","score":0.10000000000001,"n":1}`, nil}
	b["GET /v1/default/banks/b1/operations"] = fakeAnswer{200, jsonCT,
		`{"operations":[{"id":"bbbbbbbb-0000-4000-8000-000000000002","task_type":"y"},{"id":"bbbbbbbb-0000-4000-8000-000000000001","task_type":"x"}],"total":2}`, nil}
	b["GET /v1/default/banks/b1/stats"] = fakeAnswer{200, jsonCT, `{"links_by_link_type":{"temporal":2,"semantic":1}}`, nil}
	b["GET /boom"] = fakeAnswer{500, jsonCT, `{"detail":"other"}`, nil}
	b["GET /bad?limit=x"] = fakeAnswer{422, jsonCT, `{"detail":[{"type":"int_parsing","loc":["query","limit"],"msg":"other text","input":"x"}]}`, nil}
	b["GET /health"] = fakeAnswer{200, jsonCT, `{"status":"healthy","db_acquire_ms":99}`, nil}
	rep := run(t, good(), b)
	if rep.Differing != 0 {
		t.Fatalf("want no differences, got:\n%s", rep.Text())
	}
	if rep.Msg422 != 1 || rep.Msg422Equal != 0 {
		t.Errorf("422 msg stats %d/%d, want 0/1", rep.Msg422Equal, rep.Msg422)
	}
	if len(rep.Observations) != 2*len(corpus) {
		t.Errorf("%d observations", len(rep.Observations))
	}
}

func TestCorruptedAnswersAreCaught(t *testing.T) {
	cases := []struct {
		name, key string
		answer    fakeAnswer
		want      string
	}{
		{"extra key", "GET /v1/default/banks/b1", fakeAnswer{200, jsonCT,
			`{"bank_id":"b1","internal_id":"0b4c6a2e-1111-4a5b-9c3d-000000000001","created_at":"2026-03-01T09:00:00Z","score":0.1,"n":1,"extra":null}`, nil},
			`key "extra" only in B`},
		{"wrong status", "GET /v1/default/banks/b1", fakeAnswer{201, jsonCT, good()["GET /v1/default/banks/b1"].body, nil},
			"status: A 200, B 201"},
		{"+00:00 instead of Z", "GET /v1/default/banks/b1", fakeAnswer{200, jsonCT,
			`{"bank_id":"b1","internal_id":"0b4c6a2e-1111-4a5b-9c3d-000000000001","created_at":"2026-03-01T09:00:00+00:00","score":0.1,"n":1}`, nil},
			"time form"},
		{"microseconds", "GET /v1/default/banks/b1", fakeAnswer{200, jsonCT,
			`{"bank_id":"b1","internal_id":"0b4c6a2e-1111-4a5b-9c3d-000000000001","created_at":"2026-03-01T09:00:00.000000Z","score":0.1,"n":1}`, nil},
			"time form"},
		{"key order", "GET /v1/default/banks/b1", fakeAnswer{200, jsonCT,
			`{"internal_id":"0b4c6a2e-1111-4a5b-9c3d-000000000001","bank_id":"b1","created_at":"2026-03-01T09:00:00Z","score":0.1,"n":1}`, nil},
			"key order"},
		{"int vs float", "GET /v1/default/banks/b1", fakeAnswer{200, jsonCT,
			`{"bank_id":"b1","internal_id":"0b4c6a2e-1111-4a5b-9c3d-000000000001","created_at":"2026-03-01T09:00:00Z","score":0.1,"n":1.0}`, nil},
			"$.n: A 1, B 1.0"},
		{"float beyond 1e-9", "GET /v1/default/banks/b1", fakeAnswer{200, jsonCT,
			`{"bank_id":"b1","internal_id":"0b4c6a2e-1111-4a5b-9c3d-000000000001","created_at":"2026-03-01T09:00:00Z","score":0.1000001,"n":1}`, nil},
			"$.score"},
		{"time moment", "GET /v1/default/banks/b1", fakeAnswer{200, jsonCT,
			`{"bank_id":"b1","internal_id":"0b4c6a2e-1111-4a5b-9c3d-000000000001","created_at":"2026-03-01T09:00:01Z","score":0.1,"n":1}`, nil},
			"time A T0+0.000000, B T0+1.000000"},
		{"multiset content", "GET /v1/default/banks/b1/operations", fakeAnswer{200, jsonCT,
			`{"operations":[{"id":"bbbbbbbb-0000-4000-8000-000000000002","task_type":"z"},{"id":"bbbbbbbb-0000-4000-8000-000000000001","task_type":"x"}],"total":2}`, nil},
			"task_type"},
		{"redirect target", "GET /v1/default/banks/", fakeAnswer{307, jsonCT, ``, map[string]string{"Location": "{self}/v1/default/bank"}},
			"header location"},
		{"html bytes", "GET /docs", fakeAnswer{200, "text/html", "<html>b</html>", nil}, "body bytes"},
		{"422 loc", "GET /bad?limit=x", fakeAnswer{422, jsonCT, `{"detail":[{"type":"int_parsing","loc":["query","lim"],"msg":"Input should be a valid integer","input":"x"}]}`, nil},
			"detail[0].loc"},
		{"content type", "GET /health", fakeAnswer{200, "application/json; charset=utf-8", `{"status":"healthy","db_acquire_ms":1.5}`, nil},
			"header content-type"},
		{"www-authenticate on 401", "GET /denied", fakeAnswer{401, jsonCT, `{"detail":"Authentication failed: Invalid API key"}`,
			map[string]string{"WWW-Authenticate": "Bearer"}}, "header www-authenticate"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := good()
			b[c.key] = c.answer
			rep := run(t, good(), b)
			if rep.Differing != 1 || !strings.Contains(rep.Text(), c.want) {
				t.Fatalf("want one differing entry mentioning %q, got:\n%s", c.want, rep.Text())
			}
		})
	}
}

func TestNoBodyComparesStatusAndHeadersOnly(t *testing.T) {
	const ct = "text/plain; version=1.0.0; charset=utf-8"
	a := map[string]fakeAnswer{"GET /metrics": {200, ct, "# a\n", nil}}
	for _, c := range []struct {
		name   string
		answer fakeAnswer
		want   string
	}{
		{"other body", fakeAnswer{200, ct, "# b\nx 1\n", nil}, ""},
		{"status", fakeAnswer{401, ct, "# a\n", nil}, "status: A 200, B 401"},
		{"content type", fakeAnswer{200, "text/plain", "# a\n", nil}, "header content-type"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sa, sb := fakeServer(t, a), fakeServer(t, map[string]fakeAnswer{"GET /metrics": c.answer})
			cfg := &Config{A: &Side{Name: "A", BaseURL: sa.URL}, B: &Side{Name: "B", BaseURL: sb.URL},
				Entries: entries(t, `{"id":"metrics","method":"GET","path":"/metrics","no_body":true}`)}
			rep, err := Run(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if got := rep.Text(); (c.want == "") != (rep.Differing == 0) || !strings.Contains(got, c.want) {
				t.Fatalf("want diff %q, got %d differing:\n%s", c.want, rep.Differing, got)
			}
		})
	}
}

func TestSaveAndSubstitute(t *testing.T) {
	answers := func(id string) map[string]fakeAnswer {
		return map[string]fakeAnswer{
			"POST /ops":                           {200, jsonCT, fmt.Sprintf(`{"operation_id":%q}`, id), nil},
			"GET /ops/" + id:                      {200, jsonCT, fmt.Sprintf(`{"id":%q,"status":"pending"}`, id), nil},
			"GET /v1/default/banks/b1/operations": {200, jsonCT, `{"operations":[]}`, nil},
		}
	}
	sa := fakeServer(t, answers("11111111-0000-4000-8000-000000000001"))
	sb := fakeServer(t, answers("22222222-0000-4000-8000-000000000002"))
	cfg := &Config{A: &Side{Name: "A", BaseURL: sa.URL}, B: &Side{Name: "B", BaseURL: sb.URL},
		Entries: entries(t,
			`{"id":"submit","method":"POST","path":"/ops","json":{},"save":{"op":"operation_id"}}`,
			`{"id":"get","method":"GET","path":"/ops/${op}"}`)}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Differing != 0 {
		t.Fatalf("got:\n%s", rep.Text())
	}
	if rep.Observations[2].Path != "/ops/11111111-0000-4000-8000-000000000001" {
		t.Errorf("A path %s", rep.Observations[2].Path)
	}
}

func TestMatchPath(t *testing.T) {
	for _, c := range []struct {
		tmpl, path string
		want       bool
	}{
		{"/v1/default/banks/{bank_id}", "/v1/default/banks/b", true},
		{"/v1/default/banks/{bank_id}", "/v1/default/banks/", false},
		{"/v1/default/banks/{bank_id}", "/v1/default/banks/b/c", false},
		{"/files/{key:path}", "/files/a/b/c", true},
		{"/files/{key:path}", "/files/", true},
		{"/files/{key:path}", "/files", false},
		{"/d/{id:path}/chunks", "/d/trip/chunks", true},
		{"/d/{id:path}/chunks", "/d/journal/2026/02/chunks", true},
		{"/d/{id:path}/chunks", "/d/trip", false},
		{"/d/{id:path}/chunks", "/d/trip/history", false},
		{"/d/{id:path}/chunks", "/d//chunks", true},
		{"/d/{id:path}", "/d/a/chunks", true},
	} {
		if got := MatchPath(c.tmpl, c.path); got != c.want {
			t.Errorf("MatchPath(%q, %q) = %v", c.tmpl, c.path, got)
		}
	}
}

func TestRepoRulesLoad(t *testing.T) {
	rs, err := LoadRules("../../../docs/unstable-orders.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) == 0 {
		t.Fatal("no rules")
	}
}

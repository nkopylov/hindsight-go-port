package recallcmp

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const baseBody = `{"results": [{"id": "u1", "text": "Alice moved to Berlin", "fact_type": "world", "score": 0.8123456789},` +
	` {"id": "u2", "text": "Bob likes tea", "fact_type": "observation", "score": 0.5}],` +
	` "trace": {"summary": {"total_duration_seconds": 0.0123, "results_returned": 2}}, "entities": null, "chunks": null}`

func side(body string, sql ...Stmt) *Side {
	return &Side{Resp: Response{Status: 200, Body: []byte(body)}, SQL: sql}
}

var (
	semantic = Stmt{SQL: "SELECT id, text FROM public.memory_units WHERE bank_id = $1", Params: "$1 = 'b1'"}
	bankRead = Stmt{SQL: "SELECT * FROM public.banks WHERE bank_id = $1", Params: "$1 = 'b1'"}
)

func phases(names ...string) string {
	var parts []string
	for _, n := range names {
		parts = append(parts, `{"phase_name": `+n+`, "duration_seconds": 0.1}`)
	}
	return `{"trace": {"summary": {"phase_metrics": [` + strings.Join(parts, ", ") + `]}}}`
}

func testVolatile(t *testing.T) *Volatile {
	t.Helper()
	v := &Volatile{Keys: []VolatileKey{{Path: "trace.summary.total_duration_seconds", Reason: "wall time", Deviation: "P3-D10"},
		{Path: "trace.retrieval_results[].duration_seconds", Reason: "wall time", Deviation: "P3-D10"}}}
	v.Drops = []*VolatileDrop{{Path: "trace.summary.phase_metrics", Key: "phase_name", Pattern: "^retrieval_",
		Reason: "present only when the measured duration is > 0", Deviation: "P3-D10", re: regexp.MustCompile("^retrieval_")}}
	v.compile()
	return v
}

func kinds(fs []Finding) map[Kind]bool {
	m := map[Kind]bool{}
	for _, f := range fs {
		m[f.Kind] = true
	}
	return m
}

func wantOnly(t *testing.T, name string, fs []Finding, want ...Kind) {
	t.Helper()
	got := kinds(fs)
	for _, k := range want {
		if !got[k] {
			t.Errorf("%s: no %s in %v", name, k, fs)
		}
		delete(got, k)
	}
	if len(got) > 0 {
		t.Errorf("%s: unexpected findings %v", name, fs)
	}
}

func TestCompareRequestCatchesInjectedDefects(t *testing.T) {
	opts := Options{Volatile: testVolatile(t), Bytes: true}
	swapped := strings.Replace(strings.Replace(baseBody, `"id": "u1"`, `"id": "TMP"`, 1), `"id": "u2"`, `"id": "u1"`, 1)
	swapped = strings.Replace(swapped, `"id": "TMP"`, `"id": "u2"`, 1)
	cases := []struct {
		name string
		a, b *Side
		want []Kind
	}{
		{"equal", side(baseBody, semantic, bankRead), side(baseBody, bankRead, semantic), nil},
		{"volatile duration only", side(baseBody), side(strings.Replace(baseBody, "0.0123", "0.0456", 1)), []Kind{KindBytesRaw}},
		{"swapped results", side(baseBody), side(swapped), []Kind{KindOrder, KindBytesRaw, KindBytes}},
		{"score +2e-9", side(baseBody), side(strings.Replace(baseBody, "0.8123456789", "0.8123456809", 1)), []Kind{KindScore, KindBytesRaw, KindBytes}},
		{"score +5e-10 float-only bytes", side(baseBody), side(strings.Replace(baseBody, "0.8123456789", "0.8123456794", 1)), []Kind{KindBytesRaw}},
		{"text differs", side(baseBody), side(strings.Replace(baseBody, "Berlin", "Bern", 1)), []Kind{KindField, KindBytesRaw, KindBytes}},
		{"integer differs", side(baseBody), side(strings.Replace(baseBody, `"results_returned": 2`, `"results_returned": 3`, 1)), []Kind{KindField, KindBytesRaw, KindBytes}},
		{"key order", side(`{"a": 1, "b": 2}`), side(`{"b": 2, "a": 1}`), []Kind{KindBytesRaw, KindBytes}},
		{"missing key", side(`{"a": 1, "b": null}`), side(`{"a": 1}`), []Kind{KindField, KindBytesRaw, KindBytes}},
		{"extra statement", side(baseBody, semantic), side(baseBody, semantic, semantic), []Kind{KindSQL}},
		{"missing statement", side(baseBody, semantic, bankRead), side(baseBody, semantic), []Kind{KindSQL}},
		{"other parameter", side(baseBody, semantic), side(baseBody, Stmt{SQL: semantic.SQL, Params: "$1 = 'b2'"}), []Kind{KindSQL}},
		{"timing-dependent phase dropped", side(phases(`"a"`, `"retrieval_temporal_extraction"`, `"b"`)), side(phases(`"a"`, `"b"`)), []Kind{KindBytesRaw, KindBytes}},
		{"other phase missing", side(phases(`"a"`, `"c"`, `"b"`)), side(phases(`"a"`, `"b"`)), []Kind{KindField, KindBytesRaw, KindBytes}},
		{"status", &Side{Resp: Response{Status: 200, Body: []byte("{}")}}, &Side{Resp: Response{Status: 500, Body: []byte("{}")}}, []Kind{KindStatus}},
	}
	for _, c := range cases {
		wantOnly(t, c.name, CompareRequest(c.a, c.b, false, opts), c.want...)
	}
	wantOnly(t, "deviated compares status only", CompareRequest(side(baseBody), side(swapped, semantic), true, Options{}))
}

func jsonlog(t *testing.T, app, severity, msg, detail string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"dbname": "hindsight", "application_name": app, "error_severity": severity,
		"message": msg, "detail": detail})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

const llmSQL = "INSERT INTO public.llm_requests (id, bank_id, operation) VALUES ($1, $2, $3)"

func llmParams(scope string) string {
	ps := []string{"'id'", "'b1'", "'recall'", "'" + scope + "'", "'t'", "'s'", "NULL", "'openai'", "'openai/text-embedding-3-small'",
		"'success'", "'2026-03-01 09:00:00+00'", "'2026-03-01 09:00:00+00'", "'0'", "'9'", "NULL", "NULL", "NULL", "'9'"}
	var b strings.Builder
	b.WriteString("Parameters: ")
	for i, p := range ps {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("$" + strconv.Itoa(i+1) + " = " + p)
	}
	return b.String()
}

// TestLogAttribution builds a statement log in which side B reads banks once more (a bank cache on one
// side only) and writes one more llm_requests row, and checks that both are caught.
func TestLogAttribution(t *testing.T) {
	var b strings.Builder
	b.WriteString(jsonlog(t, "hs-py", "LOG", "statement: SELECT 1 FROM public.banks", ""))
	b.WriteString(jsonlog(t, MarkerApp, "LOG", "statement: "+MarkerSQL("q1"), ""))
	for _, app := range []string{"hs-py", "hs-go"} {
		b.WriteString(jsonlog(t, app, "LOG", "statement: BEGIN", ""))
		b.WriteString(jsonlog(t, app, "LOG", "execute <unnamed>: "+bankRead.SQL, "Parameters: "+bankRead.Params))
		b.WriteString(jsonlog(t, app, "LOG", "execute __asyncpg_stmt_1__: "+semantic.SQL, "Parameters: "+semantic.Params))
	}
	b.WriteString(jsonlog(t, MarkerApp, "LOG", "statement: "+MarkerSQL("q'2"), ""))
	b.WriteString(jsonlog(t, "hs-py", "LOG", "execute <unnamed>: "+semantic.SQL, "Parameters: "+semantic.Params))
	b.WriteString(jsonlog(t, "hs-go", "LOG", "execute <unnamed>: "+bankRead.SQL, "Parameters: "+bankRead.Params))
	b.WriteString(jsonlog(t, "hs-go", "LOG", "execute <unnamed>: "+semantic.SQL, "Parameters: "+semantic.Params))
	b.WriteString(jsonlog(t, "other", "LOG", "execute <unnamed>: "+semantic.SQL, "Parameters: "+semantic.Params))
	b.WriteString(jsonlog(t, "hs-go", "ERROR", "relation \"x\" does not exist", ""))
	for _, app := range []string{"hs-py", "hs-go", "hs-go"} {
		b.WriteString(jsonlog(t, app, "LOG", "execute <unnamed>: "+llmSQL, llmParams("embedding_query")))
	}
	b.WriteString(jsonlog(t, "hs-go", "LOG", "execute <unnamed>: "+llmSQL, llmParams("verification")))
	if _, err := parseLog(strings.NewReader(b.String()), "log", "hindsight", []string{"hs-py", "hs-go"}); err != ErrNoEndMarker {
		t.Fatalf("without end marker: %v", err)
	}
	b.WriteString(jsonlog(t, MarkerApp, "LOG", "statement: "+MarkerSQL(EndMarker), ""))
	lg, err := parseLog(strings.NewReader(b.String()), "log", "hindsight", []string{"hs-py", "hs-go"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(lg.Requests[BootMarker]["hs-py"]); n != 1 {
		t.Errorf("boot statements %d, want 1", n)
	}
	q1 := lg.Requests["q1"]
	if len(q1["hs-py"]) != 2 || len(q1["hs-go"]) != 2 {
		t.Fatalf("q1: %v", q1)
	}
	wantOnly(t, "q1", CompareRequest(side("{}", q1["hs-py"]...), side("{}", q1["hs-go"]...), false, Options{}))
	q2 := lg.Requests["q'2"]
	if len(q2["hs-go"]) != 3 || q2["hs-go"][2].SQL != `ERROR: relation "x" does not exist` {
		t.Fatalf("q'2 go: %v", q2["hs-go"])
	}
	wantOnly(t, "extra banks read", CompareRequest(side("{}", q2["hs-py"]...), side("{}", q2["hs-go"]...), false, Options{}), KindSQL)

	r := NewReport(ModeSelf, []string{"hs-py", "hs-go"})
	r.AddLLM(lg.LLMRows["hs-py"], lg.LLMRows["hs-go"])
	if r.LLMTraceDiff != 1 {
		t.Errorf("llmtrace_diff %d, want 1 (%v)", r.LLMTraceDiff, r.Examples[KindLLMTrace])
	}
	r.AddLLM(lg.LLMRows["hs-py"], lg.LLMRows["hs-py"])
	if r.LLMTraceDiff != 0 {
		t.Errorf("llmtrace_diff of equal runs %d", r.LLMTraceDiff)
	}
}

func TestDeviatedOutsideExpectedList(t *testing.T) {
	row := &Row{ID: "q", AnalyzerPath: "dateparser"}
	same := side("{}")
	cases := []struct {
		name string
		t    Temporal
		want []Kind
	}{
		{"equal windows", Temporal{Ran: true, PyWindow: []string{"a", "b"}, GoWindow: []string{"a", "b"}}, nil},
		{"accepted and differing", Temporal{Ran: true, PyWindow: []string{"a", "b"}, Accepted: true}, []Kind{KindDeviated}},
		{"chinese and differing", Temporal{Ran: true, GoWindow: []string{"a", "b"}, Chinese: true}, []Kind{KindDeviated}},
		{"differing, not accepted", Temporal{Ran: true, PyWindow: []string{"a", "b"}}, []Kind{KindTemporal}},
		{"accepted but equal", Temporal{Ran: true, Accepted: true}, []Kind{KindDevMismatch}},
	}
	for _, c := range cases {
		r := NewReport(ModePythonGo, []string{"hs-py", "hs-go"})
		r.Add(row, same, same, &c.t, Options{})
		got := map[Kind]bool{}
		for k, ex := range r.Examples {
			if len(ex) > 0 {
				got[k] = true
			}
		}
		for _, k := range c.want {
			if !got[k] {
				t.Errorf("%s: no %s (%v)", c.name, k, r.Examples)
			}
			delete(got, k)
		}
		if len(got) > 0 {
			t.Errorf("%s: unexpected %v", c.name, r.Examples)
		}
	}
}

func TestReportSelfCounter(t *testing.T) {
	r := NewReport(ModeSelf, []string{"hs-py", "hs-py-b"})
	r.Add(&Row{ID: "a"}, side(baseBody), side(baseBody), nil, Options{})
	r.Add(&Row{ID: "b"}, side(baseBody, semantic), side(baseBody), nil, Options{})
	r.Finish()
	if r.PythonSelfDiff == nil || *r.PythonSelfDiff != 1 || r.SQLLogDiff != 1 || r.GoSelfDiff != nil {
		t.Fatalf("self %v go %v sql %d", r.PythonSelfDiff, r.GoSelfDiff, r.SQLLogDiff)
	}
	if f := r.Failures(); len(f) != 1 || f[0] != "sqllog_diff=1" {
		t.Fatalf("failures %v", f)
	}
}

func TestParseParams(t *testing.T) {
	ps, err := ParseParams("$1 = 'a', $2 = NULL, $3 = 'it''s, $4 = x', $4 = ''")
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 4 || *ps[0] != "a" || ps[1] != nil || *ps[2] != "it's, $4 = x" || *ps[3] != "" {
		t.Fatalf("%v", ps)
	}
	for _, bad := range []string{"$2 = 'a'", "$1 = 'a", "$1 = a", "$1 = 'a',$2 = 'b'"} {
		if _, err := ParseParams(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestFilter(t *testing.T) {
	rows := []*Row{
		{ID: "a", Profile: "hermes", Cats: []string{"date"}, Body: `{"query": "x", "trace": false}`, AnalyzerPath: "dateparser"},
		{ID: "b", Profile: "variant", Cats: []string{"dims:include,min_scores"}, Body: `{"query": "x", "min_scores": {"reranker": 0.1}, "trace": true}`, AnalyzerPath: "none"},
		{ID: "c", Profile: "variant", Cats: []string{"dims:prefer_observations"}, Body: `{"query": "x", "min_scores": {"reranker": null}}`, AnalyzerPath: "extract_period"},
	}
	ids := func(include, exclude []string) string {
		var in, ex []Filter
		for _, s := range include {
			f, err := ParseFilter(s)
			if err != nil {
				t.Fatal(err)
			}
			in = append(in, f)
		}
		for _, s := range exclude {
			f, err := ParseFilter(s)
			if err != nil {
				t.Fatal(err)
			}
			ex = append(ex, f)
		}
		var out []string
		for _, r := range Select(rows, in, ex) {
			out = append(out, r.ID)
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct {
		in, ex []string
		want   string
	}{
		{[]string{"profile=hermes"}, nil, "a"},
		{[]string{"include|prefer"}, nil, "b,c"},
		{[]string{"min_scores.reranker|profile=hermes"}, nil, "a,b"},
		{[]string{"trace=true"}, nil, "b"},
		{nil, []string{"analyzer_path=dateparser"}, "b,c"},
		{[]string{"profile=variant"}, []string{"cat=dims:prefer_observations"}, "b"},
	} {
		if got := ids(c.in, c.ex); got != c.want {
			t.Errorf("filter %v exclude %v: %s, want %s", c.in, c.ex, got, c.want)
		}
	}
	if _, err := ParseFilter("nokey=1"); err == nil {
		t.Error("unknown key accepted")
	}
}

func TestVolatilePaths(t *testing.T) {
	v := testVolatile(t)
	if !v.Match([]string{"trace", "retrieval_results", "[]", "duration_seconds"}) {
		t.Error("array path not matched")
	}
	if v.Match([]string{"trace", "retrieval_results", "[]", "score"}) || v.Match([]string{"trace", "summary"}) {
		t.Error("matched too much")
	}
	if got := splitPath("a[][].b"); strings.Join(got, "/") != "a/[]/[]/b" {
		t.Errorf("splitPath %v", got)
	}
}

func TestReportLockedRowSkipsSQL(t *testing.T) {
	r := NewReport(ModeGolden, []string{"golden", "hs-go"})
	r.Add(&Row{ID: "locked", Lock: "banks"}, side(baseBody, semantic), side(baseBody), nil, Options{})
	r.Add(&Row{ID: "plain"}, side(baseBody, semantic), side(baseBody, bankRead), nil, Options{})
	if r.SQLLogDiff != 1 || r.SQLStatements != [2]int{2, 1} {
		t.Fatalf("sql diff %d, statements %v", r.SQLLogDiff, r.SQLStatements)
	}
}

func TestNoSQL(t *testing.T) {
	r := NewReport(ModeSelf, []string{"a", "b"})
	r.Add(&Row{ID: "x"}, side(baseBody, semantic), side(baseBody, bankRead), nil, Options{NoSQL: true})
	if r.SQLLogDiff != 0 || r.DifferingRequests != 0 {
		t.Fatalf("sql diff %d, differing %d", r.SQLLogDiff, r.DifferingRequests)
	}
}

func TestCrossPlatformScores(t *testing.T) {
	mk := func(sem, other string) *Side {
		return side(`{"results": [{"id": "u1", "scores": {"semantic": ` + sem + `, "keyword": null}, "weight": ` + other + `}]}`)
	}
	near := mk("0.4495011148383288", "0.5")
	far := mk("0.44950119213705486", "0.5")
	bytesOnly := Options{Bytes: true}
	cross := Options{Bytes: true, CrossPlatform: true}
	wantOnly(t, "same platform", CompareRequest(near, far, false, bytesOnly), KindScore, KindBytesRaw, KindBytes)
	wantOnly(t, "cross-platform scores", CompareRequest(near, far, false, cross), KindBytesRaw)
	wantOnly(t, "cross-platform beyond 1e-6", CompareRequest(near, mk("0.4495031148383288", "0.5"), false, cross),
		KindScore, KindBytesRaw, KindBytes)
	wantOnly(t, "cross-platform outside scores", CompareRequest(mk("0.5", "0.4495011148383288"), mk("0.5", "0.44950119213705486"), false, cross),
		KindScore, KindBytesRaw, KindBytes)
}

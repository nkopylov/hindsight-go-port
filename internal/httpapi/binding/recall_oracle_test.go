//go:build oracle

package binding_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding/g4"
)

const recallRoutePath = "/v1/default/banks/{bank_id}/memories/recall"

var recallFieldValues = map[string][]string{
	"query":               {`"hello world"`, `""`, `"   "`, `"!!!"`, `"日本"`, `"_"`, `5`, `null`, `["a"]`, `"Кто прилетает?"`, `"a\u0000b"`},
	"types":               {`null`, `[]`, `["world"]`, `["observation","world"]`, `["opinion"]`, `["x"]`, `"world"`, `[1]`},
	"prefer_observations": {`null`, `true`, `false`, `"yes"`, `2`},
	"rerank": {`null`, `{}`, `{"prune":true}`, `{"dedup":false}`, `{"prune":null,"dedup":null}`, `{"prune":"yes","dedup":0}`,
		`{"prune":"x"}`, `{"zz":1}`, `3`, `[]`},
	"budget":          {`"low"`, `"mid"`, `"high"`, `"LOW"`, `"x"`, `null`, `1`},
	"max_tokens":      {`0`, `1`, `4096`, `-5`, `"12"`, `1.5`, `2.0`, `null`, `true`},
	"trace":           {`true`, `false`, `"true"`, `null`, `0`},
	"query_timestamp": {`null`, `"2023-05-30T23:40:00"`, `"2023-05-30T23:40:00Z"`, `"bad"`, `5`, `""`},
	"include": {`null`, `{}`, `{"entities":null}`, `{"entities":{}}`, `{"entities":{"max_tokens":7}}`, `{"entities":{"max_tokens":"7"}}`,
		`{"entities":{"max_tokens":null}}`, `{"chunks":{}}`, `{"chunks":null}`, `{"chunks":{"max_tokens":100}}`, `{"chunks":5}`,
		`{"source_facts":{}}`, `{"source_facts":{"max_tokens":10,"max_tokens_per_observation":2}}`, `{"source_facts":null}`,
		`{"entities":null,"chunks":null,"source_facts":null}`, `{"zz":1}`, `[]`, `"x"`},
	"tags":       {`null`, `[]`, `["a"]`, `["a","b"]`, `"a"`, `[1]`, `[null]`},
	"tags_match": {`"any"`, `"all"`, `"any_strict"`, `"all_strict"`, `"exact"`, `"x"`, `null`},
	"tag_groups": {`null`, `[]`, `[{"tags":["a"]}]`, `[{"tags":["a"],"match":"any"}]`, `[{"tags":["a"],"resolve":"fuzzy"}]`,
		`[{"and":[{"tags":["a"]},{"tags":["b"],"match":"all"}]}]`, `[{"or":[{"tags":["a"]},{"not":{"tags":["x"],"match":"any_strict"}}]}]`,
		`[{"not":{"tags":["x"]}}]`, `[{"tags":"a"}]`, `[{"match":"any"}]`, `[{"tags":["a"],"match":"nope"}]`, `[{"and":[]}]`,
		`[{"or":{"tags":["a"]}}]`, `[{"not":[]}]`, `[{}]`, `[5]`, `{"tags":["a"]}`, `[{"tags":["a"],"zz":1}]`,
		`[{"and":[{"tags":["a"]}],"or":[]}]`},
	"min_scores": {`null`, `{}`, `{"semantic":0.1}`, `{"keyword":1,"final":0.5}`, `{"reranker":"0.2"}`, `{"final":"x"}`,
		`{"semantic":null}`, `{"zz":1}`, `0.5`},
	"temporal_window": {`null`, `{}`, `{"start":"2023-04-01T00:00:00Z"}`, `{"start":"2023-04-01T00:00:00Z","end":"2023-06-30"}`,
		`{"start":"2023-04-01T00:00:00.4+01:00","end":"2023-04-01 01:02"}`, `{"start":"2023-04-01T00:00:00","end":1700000000}`,
		`{"start":"2023-04-01","end":1700000000.5}`, `{"start":"2023-04-02","end":"2023-04-01"}`, `{"start":"x","end":"2023"}`,
		`{"start":true,"end":null}`, `{"start":"2023-04-01T25:00:00","end":"2023-13-01"}`, `{"start":"20230401","end":"now"}`,
		`{"start":"2023-04-01T00:00:00+0530","end":"2023-04-01T00:00:00.000Z"}`, `{"start":"1700000000","end":"17000000000000"}`,
		`{"start":1e20,"end":-1}`, `{"start":"2023-02-29T00:00:00","end":"2024-02-29T23:59:60"}`,
		`{"start":"2023-04-01T00:00:00.1234567890123","end":"2023-04-01T00:00:00,5"}`, `{"start":"2023-04-01t00:00:00z","end":"2023-04-01T00:00:00+01"}`,
		`{"start":"0001-01-01T00:00:00","end":"9999-12-31T23:59:59.999999+23:59"}`, `{"start":"2023-04-01T00:00:00-00:00","end":"2023-04-01T00:00:00.000001-00:01"}`,
		`{"start":"2026-02-20T00:00:00+01:00","end":"2026-03-01T00:00:00+01:00"}`, `{"start":" 2023-04-01","end":"2023-04-01 "}`,
		`{"start":"2023-4-01","end":"2023/04/01"}`, `{"start":"2023-04-01T00","end":"2023-04-01T00:00:00.+01:00"}`,
		`{"start":-1e20,"end":"-5"}`, `{"start":"2023-04-01T00:00:00+01:00","end":"2023-04-01T00:00:00+02:00"}`,
		`{"start":"9999999999999999","end":"1.5"}`, `{"start":[],"end":{}}`, `{"start":"2023-04-01T12:00:00Z","end":"2023-04-01T11:00:00-02:00","zz":1}`, `5`},
}

var recallFields = []string{"query", "types", "prefer_observations", "rerank", "budget", "max_tokens", "trace", "query_timestamp",
	"include", "tags", "tags_match", "tag_groups", "min_scores", "temporal_window"}

// recallBody is a body with query set to a valid value unless chosen, and a random subset of the
// other fields with random values.
func recallBody(r *rand.Rand) string {
	var parts []string
	for _, f := range recallFields {
		chance := 3
		if f == "query" {
			chance = 6
		}
		if r.IntN(chance) == 0 && f != "query" {
			continue
		}
		vals := recallFieldValues[f]
		v := vals[r.IntN(len(vals))]
		if f == "query" && r.IntN(chance) != 0 {
			v = `"what happened?"`
		}
		parts = append(parts, `"`+f+`": `+v)
	}
	if r.IntN(10) == 0 {
		parts = append(parts, `"zz_unknown": 1`)
	}
	r.Shuffle(len(parts), func(i, j int) { parts[i], parts[j] = parts[j], parts[i] })
	return "{" + strings.Join(parts, ", ") + "}"
}

// TestOracleRecallBinding binds recall bodies on both sides: the recall route's G4 suite, one body
// per listed field value, and -oracle.n random combinations.
func TestOracleRecallBinding(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	var route httpapi.Route
	for _, rt := range httpapi.Routes {
		if rt.Path == recallRoutePath {
			route = rt
		}
	}
	rs, err := binding.Route(route.Index)
	if err != nil {
		t.Fatal(err)
	}
	var cases []g4.Case
	for _, c := range g4.Cases(route, rs) {
		if !c.Routing {
			cases = append(cases, c)
		}
	}
	path := g4.FillPath(recallRoutePath, nil)
	mk := func(name, body string) g4.Case {
		return g4.Case{Name: name, Method: "POST", Path: path, Headers: [][2]string{{"Content-Type", "application/json"}}, Body: &body}
	}
	for _, f := range recallFields {
		for _, v := range recallFieldValues[f] {
			body := `{"query": "what happened?", "` + f + `": ` + v + `}`
			if f == "query" {
				body = `{"query": ` + v + `}`
			}
			cases = append(cases, mk("field:"+f, body))
		}
	}
	cases = append(cases, mk("tags+groups", `{"query": "q", "tags": ["a"], "tag_groups": [{"tags": ["b"]}]}`),
		mk("tags+groups-empty", `{"query": "q", "tags": [], "tag_groups": []}`),
		mk("tags+groups+bad-query", `{"query": "", "tags": ["a"], "tag_groups": [{"tags": ["b"]}]}`))
	for i := 0; i < oracletest.N(); i++ {
		cases = append(cases, mk("fuzz", recallBody(r)))
	}
	calls := make([]oracle.BatchCall, 0, len(cases))
	kept := cases[:0]
	for _, c := range cases {
		req, ok := toOracle(c)
		if !ok {
			continue
		}
		calls = append(calls, oracle.BatchCall{Fn: "binding.request", Args: req})
		kept = append(kept, c)
	}
	cases = kept
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatalf("oracle: %v", err)
	}
	h := goServer(t)
	mismatches, reachedN, lists := 0, 0, 0
	types := map[string]int{}
	for i, want := range res {
		c := cases[i]
		if want.Err != nil {
			t.Fatalf("%s: oracle error %v", c.Name, want.Err)
		}
		var py response
		if err := json.Unmarshal(want.Raw, &py); err != nil {
			t.Fatal(err)
		}
		delete(py.Headers, "x-oracle-reached")
		if py.Status == reached {
			reachedN++
		}
		errorTypes(py.Body, types)
		gor := serveGo(h, c)
		v := compare(py, gor)
		if v.listDetail {
			lists++
		}
		if !v.ok || (v.listDetail && !v.fullOK) {
			mismatches++
			if v.why == "" {
				v.why = "422 body:\n    python " + py.Body + "\n    go     " + gor.Body
			}
			if mismatches <= 25 {
				t.Errorf("%s body=%s:\n  %s", c.Name, c.BodyBytes(), v.why)
			}
		}
	}
	t.Logf("%d recall cases: %d bound, %d list-detail 422s, %d mismatches (status, body or any msg/input/ctx); error types %v",
		len(cases), reachedN, lists, mismatches, types)
}

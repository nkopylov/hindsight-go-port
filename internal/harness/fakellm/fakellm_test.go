package fakellm

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const repoRoot = "../../.."

func newServer(t *testing.T, o Options) *Server {
	t.Helper()
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type reply struct {
	status  int
	header  http.Header
	body    []byte
	content string
	finish  string
}

func post(t *testing.T, s *Server, path string, body []byte, header map[string]string) reply {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	out := reply{status: rec.Code, header: rec.Header(), body: rec.Body.Bytes()}
	var c struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(out.body, &c) == nil && len(c.Choices) == 1 {
		out.content, out.finish = c.Choices[0].Message.Content, c.Choices[0].FinishReason
	}
	return out
}

func chatBody(t *testing.T, msgs []map[string]any, extra map[string]any) []byte {
	t.Helper()
	body := map[string]any{"model": "openai/gpt-6-luna", "messages": msgs}
	for k, v := range extra {
		body[k] = v
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func compile(t *testing.T, schemaJSON []byte) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaJSON))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource("schema.json", doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

func validate(t *testing.T, sch *jsonschema.Schema, content, where string) map[string]any {
	t.Helper()
	inst, err := jsonschema.UnmarshalJSON(strings.NewReader(content))
	if err != nil {
		t.Fatalf("%s: content is not JSON: %v\n%.300s", where, err, content)
	}
	if err := sch.Validate(inst); err != nil {
		t.Fatalf("%s: content does not fit the schema: %v\n%.600s", where, err, content)
	}
	m, _ := inst.(map[string]any)
	return m
}

const sampleUser = "Return valid json only.\n\nExtract facts from the following chunk.\n\nChunk: 1/1\n" +
	"Event Date: Sunday, March 01, 2026 (2026-03-01T09:30:00+01:00)\nContext: none\n\nContent:\n" +
	"Last Tuesday, Marisol Quennell adopted a three-legged greyhound named Biscuit from the shelter on Harrow Street. " +
	"Biscuit sleeps all day because Marisol Quennell walks him for hours. Hi! " +
	"On 12 May 2025 the shelter in Overton closed.\n\nWrite each fact in the language the Content above is written in."

func TestExtractionFromContent(t *testing.T) {
	s := newServer(t, Options{})
	schemaText, err := os.ReadFile(filepath.Join(repoRoot, "testdata/schemas/retain/concise-causal_on-pattern_off-optdims_off-labels_none/provider.json"))
	if err != nil {
		t.Fatal(err)
	}
	body := chatBody(t, []map[string]any{
		{"role": "system", "content": "Extract SIGNIFICANT facts from text.\n\n" + schemaInstruction + string(schemaText)},
		{"role": "user", "content": sampleUser},
	}, map[string]any{"response_format": map[string]any{"type": "json_object"}})
	r := post(t, s, "/v1/chat/completions", body, nil)
	if r.status != 200 {
		t.Fatalf("status %d: %s", r.status, r.body)
	}
	got := validate(t, compile(t, schemaText), r.content, "sample")
	facts := got["facts"].([]any)
	if len(facts) != 3 {
		t.Fatalf("want 3 facts (the greeting dropped), got %d: %s", len(facts), r.content)
	}
	f0, f1, f2 := facts[0].(map[string]any), facts[1].(map[string]any), facts[2].(map[string]any)
	if f0["occurred_start"] != "2026-02-24" || f0["fact_kind"] != "event" {
		t.Errorf("last Tuesday before 2026-03-01: %v %v", f0["occurred_start"], f0["fact_kind"])
	}
	if ents := f0["entities"].([]any); !slices.Contains(ents, any("Marisol Quennell")) || !slices.Contains(ents, any("Harrow Street")) {
		t.Errorf("entities %v", ents)
	}
	if f0["where"] != "Harrow Street" {
		t.Errorf("where %v", f0["where"])
	}
	if rel, _ := f1["causal_relations"].([]any); len(rel) != 1 {
		t.Errorf("causal link from 'because' missing: %v", f1["causal_relations"])
	}
	if f2["occurred_start"] != "2025-05-12" || f2["occurred_end"] != "2025-05-12" {
		t.Errorf("explicit date: %v", f2)
	}
}

func TestExtractionRuDe(t *testing.T) {
	cases := []struct {
		content, date string
		entity        string
	}{
		{"На прошлой неделе Анастасия Кравчук из Екатеринбурга начала учить испанский язык 5 марта 2026 года.", "2026-03-05", "Анастасия Кравчук"},
		{"Vorgestern feierte Bärbel Kühnapfel ihren 60. Geburtstag im Gasthaus in Überlingen.", "2026-02-27", "Bärbel Kühnapfel"},
		{"Im März 2025 zog Jörg Weiß nach Köln.", "2025-03-01", "Jörg Weiß"},
	}
	s := newServer(t, Options{})
	sch := compile(t, mustRead(t, "testdata/schemas/retain/concise-causal_on-pattern_on-optdims_off-labels_none/strict.json"))
	for _, c := range cases {
		user := strings.Replace(sampleUser, sampleUser[strings.Index(sampleUser, "Last Tuesday"):strings.Index(sampleUser, "\n\nWrite each")], c.content, 1)
		body := chatBody(t, []map[string]any{{"role": "system", "content": "x"}, {"role": "user", "content": user}},
			map[string]any{"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{
				"name": "r", "strict": true, "schema": json.RawMessage(mustRead(t, "testdata/schemas/retain/concise-causal_on-pattern_on-optdims_off-labels_none/strict.json"))}}})
		r := post(t, s, "/v1/chat/completions", body, nil)
		got := validate(t, sch, r.content, c.content)
		facts := got["facts"].([]any)
		if len(facts) != 1 {
			t.Fatalf("%s: %s", c.content, r.content)
		}
		f := facts[0].(map[string]any)
		if f["occurred_start"] != c.date {
			t.Errorf("%s: occurred_start %v, want %s", c.content, f["occurred_start"], c.date)
		}
		if !slices.Contains(f["entities"].([]any), any(c.entity)) {
			t.Errorf("%s: entities %v", c.content, f["entities"])
		}
	}
}

// TestExtractionLabels: the labels object is filled from the fact, so label entities and tags reach a retain.
func TestExtractionLabels(t *testing.T) {
	content := "At the clinic in Overton, Marisol Quennell felt happy and planned a health check for school."
	user := strings.Replace(sampleUser, sampleUser[strings.Index(sampleUser, "Last Tuesday"):strings.Index(sampleUser, "\n\nWrite each")], content, 1)
	s := newServer(t, Options{})
	for _, c := range []struct{ labels, want string }{
		{"enum", `{"topic": "health", "mood": ["happy"]}`},
		{"text", `{"note": "Overton", "people": ["Overton", "Marisol Quennell"]}`},
		{"map", `{"appointment": [{"who": "Overton", "where": [{"city": "Overton", "kind": "clinic"}], "tags": ["Overton", "Marisol Quennell"], "status": ["planned"]}], "place": [{"name": "Overton"}]}`},
	} {
		text := mustRead(t, "testdata/schemas/retain/concise-causal_on-pattern_off-optdims_off-labels_"+c.labels+"/strict.json")
		body := chatBody(t, []map[string]any{{"role": "system", "content": "x"}, {"role": "user", "content": user}},
			map[string]any{"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{
				"name": "r", "strict": true, "schema": json.RawMessage(text)}}})
		got := validate(t, compile(t, text), post(t, s, "/v1/chat/completions", body, nil).content, c.labels)
		var want any
		if err := json.Unmarshal([]byte(c.want), &want); err != nil {
			t.Fatal(err)
		}
		if l := got["facts"].([]any)[0].(map[string]any)["labels"]; !reflect.DeepEqual(l, want) {
			t.Errorf("%s: labels %v, want %v", c.labels, l, want)
		}
	}
}

func mustRead(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// consolidationUser has two facts: F1 near-identical to O1, F2 new.
const consolidationUser = "Return valid json only.\n\n## INPUT\n\n### New facts\n\n" +
	"[F1] Marisol Quennell adopted a greyhound named Biscuit. | Involving: Marisol (mentioned_at=2026-03-01T09:30Z)\n" +
	"  closest existing observations: O1, O2 (stated after this fact)\n" +
	"[F2] The shelter on Harrow Street closed in May. (mentioned_at=2026-03-01T09:30Z)\n" +
	"  closest existing observations: O2\n\n### Existing observations\n\n[\n" +
	`{"id": "O1", "text": "Marisol Quennell adopted a greyhound named Biscuit.", "proof_count": 1},` + "\n" +
	`{"id": "O2", "text": "Overton has a bakery.", "proof_count": 1}` + "\n]"

// TestGoldenSchemas answers a request built on every golden response schema, soft and strict,
// and validates the answer against that schema.
func TestGoldenSchemas(t *testing.T) {
	s := newServer(t, Options{})
	n := 0
	for _, group := range []string{"retain", "retain-extra", "consolidation", "delta", "reflect", "structured-output"} {
		dirs, err := filepath.Glob(filepath.Join(repoRoot, "testdata/schemas", group, "*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, dir := range dirs {
			user := sampleUser
			if group == "consolidation" {
				user = consolidationFor(filepath.Base(dir))
			}
			for _, variant := range []string{"provider", "strict"} {
				text, err := os.ReadFile(filepath.Join(dir, variant+".json"))
				if err != nil {
					continue
				}
				var body []byte
				if variant == "provider" {
					body = chatBody(t, []map[string]any{
						{"role": "system", "content": "head\n\n" + schemaInstruction + string(text)},
						{"role": "user", "content": user}}, map[string]any{"response_format": map[string]any{"type": "json_object"}})
				} else {
					body = chatBody(t, []map[string]any{{"role": "system", "content": "head"}, {"role": "user", "content": user}},
						map[string]any{"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{
							"name": "response", "strict": true, "schema": json.RawMessage(text)}}})
				}
				r := post(t, s, "/v1/chat/completions", body, nil)
				if r.status != 200 {
					t.Fatalf("%s/%s: status %d", dir, variant, r.status)
				}
				got := validate(t, compile(t, text), r.content, dir+"/"+variant)
				if group == "retain" && !strings.HasPrefix(filepath.Base(dir), "chunks") {
					if facts, _ := got["facts"].([]any); len(facts) != 3 {
						t.Errorf("%s/%s: %d facts", dir, variant, len(facts))
					}
				}
				if group == "consolidation" && strings.HasPrefix(filepath.Base(dir), "facts-8") {
					checkConsolidation(t, got)
				}
				n++
			}
		}
	}
	if n < 300 {
		t.Fatalf("only %d schema variants checked", n)
	}
	t.Logf("%d schema variants", n)
}

func checkConsolidation(t *testing.T, got map[string]any) {
	t.Helper()
	facts := got["facts"].([]any)
	if len(facts) != 2 {
		t.Fatalf("consolidation: %v", got)
	}
	f1, f2 := facts[0].(map[string]any), facts[1].(map[string]any)
	ex := f1["existing"].([]any)
	if ex[0].(map[string]any)["effect"] != "repeats" || f1["adds"] != "no" {
		t.Errorf("F1 should repeat O1: %v", f1)
	}
	if f2["adds"] != "yes" || len(f2["new"].([]any)) != 1 {
		t.Errorf("F2 should add a new observation: %v", f2)
	}
}

// consolidationFor keeps as many facts of consolidationUser as the facts-N schema pins ids for.
func consolidationFor(variant string) string {
	end := strings.Index(consolidationUser, "### Existing")
	switch strings.Replace(variant, "facts-strict-", "facts-", 1) {
	case "facts-0":
		return consolidationUser[:strings.Index(consolidationUser, "[F1]")] + consolidationUser[end:]
	case "facts-1":
		return consolidationUser[:strings.Index(consolidationUser, "[F2]")] + consolidationUser[end:]
	}
	return consolidationUser
}

// TestRecordedRequests answers every phase-0 recorded chat request (real request shapes): 200,
// identical bytes on a second call, schema-valid JSON wherever the request carried a schema.
func TestRecordedRequests(t *testing.T) {
	s := newServer(t, Options{})
	kinds := map[kind]int{}
	var facts, ents, events, causal, newObs, changed int
	for _, corpus := range []string{"synthetic", "locomo"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, "recordings", corpus), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Base(filepath.Dir(path)) != "chat" {
				return err
			}
			var rec struct {
				KeyObj struct {
					Body json.RawMessage `json:"body"`
				} `json:"key_obj"`
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &rec); err != nil {
				return err
			}
			r1 := post(t, s, "/v1/chat/completions", rec.KeyObj.Body, nil)
			r2 := post(t, s, "/v1/chat/completions", rec.KeyObj.Body, nil)
			if r1.status != 200 || !bytes.Equal(r1.body, r2.body) {
				t.Fatalf("%s: status %d, deterministic %v", path, r1.status, bytes.Equal(r1.body, r2.body))
			}
			var req chatRequest
			_ = json.Unmarshal(rec.KeyObj.Body, &req)
			k, sch := classify(&req)
			kinds[k]++
			if sch.root == nil {
				return nil
			}
			text, _ := pyjson.Dumps(sch.root, pyjson.Options{})
			got := validate(t, compile(t, []byte(text)), r1.content, path)
			switch k {
			case kindExtract:
				for _, f := range got["facts"].([]any) {
					fm := f.(map[string]any)
					facts++
					ents += len(fm["entities"].([]any))
					if fm["occurred_start"] != nil {
						events++
					}
					if fm["causal_relations"] != nil {
						causal++
					}
				}
			case kindConsolidate:
				for _, f := range got["facts"].([]any) {
					fm := f.(map[string]any)
					newObs += len(fm["new"].([]any))
					for _, c := range fm["existing"].([]any) {
						if e := c.(map[string]any)["effect"]; e == "changes" || e == "repeats" {
							changed++
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("kinds %v; extraction: %d facts, %d entities, %d dated, %d causal; consolidation: %d new, %d repeats/changes",
		kinds, facts, ents, events, causal, newObs, changed)
	if kinds[kindExtract] == 0 || kinds[kindConsolidate] == 0 || kinds[kindDedup] == 0 || kinds[kindText] == 0 {
		t.Errorf("a request kind was not recognised: %v", kinds)
	}
	if facts < kinds[kindExtract] || ents < facts || events == 0 || causal == 0 || newObs == 0 || changed == 0 {
		t.Errorf("answers too thin: facts %d ents %d events %d causal %d new %d changed %d", facts, ents, events, causal, newObs, changed)
	}
}

func TestProbe(t *testing.T) {
	s := newServer(t, Options{})
	r := post(t, s, "/v1/chat/completions", chatBody(t, []map[string]any{{"role": "user", "content": "Say 'ok'"}},
		map[string]any{"max_completion_tokens": 16000}), nil)
	if r.status != 200 || r.content != "ok" {
		t.Fatalf("probe: %d %q", r.status, r.content)
	}
	var b struct {
		Usage map[string]any `json:"usage"`
	}
	_ = json.Unmarshal(r.body, &b)
	if b.Usage["prompt_tokens"].(float64) <= 0 || b.Usage["cost"].(float64) != 0 {
		t.Errorf("usage %v", b.Usage)
	}
}

func extractBody(t *testing.T, user string, assistantTurn bool) []byte {
	msgs := []map[string]any{
		{"role": "system", "content": schemaInstruction + string(mustRead(t, "testdata/schemas/retain/concise-causal_on-pattern_off-optdims_off-labels_none/provider.json"))},
		{"role": "user", "content": user},
	}
	if assistantTurn {
		msgs = append(msgs, map[string]any{"role": "assistant", "content": "{}"}, map[string]any{"role": "user", "content": "again"})
	}
	return chatBody(t, msgs, map[string]any{"response_format": map[string]any{"type": "json_object"}})
}

func TestFaults(t *testing.T) {
	normal := post(t, newServer(t, Options{}), "/v1/chat/completions", extractBody(t, sampleUser, false), nil).content
	cases := []struct {
		spec   string
		status int
		check  func(r reply) bool
	}{
		{FaultMalformed, 200, func(r reply) bool { return !json.Valid([]byte(r.content)) && r.finish == "stop" }},
		{FaultTruncated, 200, func(r reply) bool {
			return !json.Valid([]byte(r.content)) && r.finish == "length" && strings.HasPrefix(normal, r.content)
		}},
		{FaultWrongSchema, 200, func(r reply) bool { return json.Valid([]byte(r.content)) && !strings.Contains(r.content, `"facts"`) }},
		{FaultDriftedKeys, 200, func(r reply) bool {
			return strings.Contains(r.content, `"facts"`) && !strings.Contains(r.content, `"what"`)
		}},
		{FaultEmpty, 200, func(r reply) bool { return r.content == "" }},
		{FaultProse, 200, func(r reply) bool { return !json.Valid([]byte(r.content)) }},
		{"429", 429, func(r reply) bool {
			return r.header.Get("Retry-After") == "1" && strings.Contains(string(r.body), "rate_limit_error")
		}},
		{"http500", 500, func(r reply) bool { return strings.Contains(string(r.body), "server_error") }},
		{"http401", 401, func(r reply) bool { return strings.Contains(string(r.body), "authentication_error") }},
		{FaultContextLength, 400, func(r reply) bool { return strings.Contains(string(r.body), "maximum context length") }},
	}
	for _, c := range cases {
		for _, via := range []string{"header", "marker", "default"} {
			opts, header, user := Options{}, map[string]string(nil), sampleUser
			switch via {
			case "header":
				header = map[string]string{FaultHeader: c.spec}
			case "marker":
				user = strings.Replace(sampleUser, "Hi!", "Hi! [[fake-fault:"+c.spec+"]]", 1)
			case "default":
				opts.Fault = c.spec
			}
			s := newServer(t, opts)
			r := post(t, s, "/v1/chat/completions", extractBody(t, user, false), header)
			if r.status != c.status || !c.check(r) {
				t.Errorf("%s via %s: status %d finish %q body %.200s", c.spec, via, r.status, r.finish, r.body)
			}
			again := post(t, s, "/v1/chat/completions", extractBody(t, user, true), header)
			if again.status != 200 || !json.Valid([]byte(again.content)) {
				t.Errorf("%s via %s: a re-ask should get the normal answer, got %d %.200s", c.spec, via, again.status, again.body)
			}
		}
	}
}

func TestFaultCountsAndAlways(t *testing.T) {
	s := newServer(t, Options{})
	body := extractBody(t, sampleUser, false)
	h := map[string]string{FaultHeader: "429:2"}
	for i, want := range []int{429, 429, 200, 200} {
		if r := post(t, s, "/v1/chat/completions", body, h); r.status != want {
			t.Fatalf("call %d: %d, want %d", i+1, r.status, want)
		}
	}
	h = map[string]string{FaultHeader: "empty:always"}
	if r := post(t, s, "/v1/chat/completions", extractBody(t, sampleUser, true), h); r.status != 200 || r.content != "" {
		t.Fatalf("always applies to a re-ask: %q", r.content)
	}
	if _, err := ParseFault("nonsense"); err == nil {
		t.Fatal("unknown mode accepted")
	}
	if _, err := ParseFault("429:0"); err == nil {
		t.Fatal("count 0 accepted")
	}
}

func TestSlowAndTimeout(t *testing.T) {
	s := newServer(t, Options{})
	var slept []time.Duration
	s.sleep = func(ctx context.Context, d time.Duration) bool {
		slept = append(slept, d)
		return ctx.Err() == nil
	}
	r := post(t, s, "/v1/chat/completions", extractBody(t, sampleUser, false), map[string]string{FaultHeader: "slow:250"})
	if r.status != 200 || !json.Valid([]byte(r.content)) || len(slept) != 1 || slept[0] != 250*time.Millisecond {
		t.Fatalf("slow: %d %v", r.status, slept)
	}

	s2 := newServer(t, Options{MaxHang: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(extractBody(t, sampleUser, false))).WithContext(ctx)
	req.Header.Set(FaultHeader, FaultTimeout)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { s2.Handler().ServeHTTP(rec, req); close(done) }()
	cancel()
	<-done
	if rec.Body.Len() != 0 {
		t.Fatalf("timeout answered a cancelled request: %s", rec.Body.Bytes())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(extractBody(t, sampleUser, false)))
	req.Header.Set(FaultHeader, FaultTimeout)
	s2.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("timeout after MaxHang: %d", rec.Code)
	}
}

// TestEmbeddingsMatchDevstub compares the answer bytes with harness/devstub/devstub.py.
func TestEmbeddingsMatchDevstub(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	bodies := []string{
		`{"input": ["Marisol adopted Biscuit.", "Анастасия Кравчук учит испанский", "Bärbel Kühnapfel, Straße", "", "test"], "model": "openai/text-embedding-3-small", "encoding_format": "base64"}`,
		`{"input": "ping", "model": "m", "dimensions": 8}`,
		`{"input": ["ﬃ ß İstanbul 123_x"], "model": "m", "dimensions": 16, "encoding_format": "float"}`,
	}
	script := "import json,sys\nsys.path.insert(0, sys.argv[1])\nimport devstub\n" +
		"print(json.dumps(devstub.answer(json.loads(sys.stdin.read())), ensure_ascii=False), end='')\n"
	s := newServer(t, Options{})
	for _, b := range bodies {
		cmd := exec.Command(py, "-I", "-c", script, filepath.Join(repoRoot, "harness/devstub"))
		cmd.Stdin = strings.NewReader(b)
		want, err := cmd.Output()
		if err != nil {
			t.Fatalf("devstub: %v", err)
		}
		r := post(t, s, "/v1/embeddings", []byte(b), nil)
		if r.status != 200 || !bytes.Equal(r.body, want) {
			t.Fatalf("embeddings differ from devstub for %s:\n go %.300s\n py %.300s", b, r.body, want)
		}
	}
	if r := post(t, s, "/embeddings", []byte(`{"input": 5}`), nil); r.status != 400 {
		t.Fatalf("bad input: %d", r.status)
	}
	if r := post(t, s, "/v1/embeddings", []byte(bodies[1]), map[string]string{FaultHeader: "http503"}); r.status != 503 {
		t.Fatalf("embedding fault: %d", r.status)
	}
}

// TestExactFakeProfile: exact-fake gives the server exactly the exact-retain env, so its fixtures
// carry exact-retain request keys.
func TestExactFakeProfile(t *testing.T) {
	vars := map[string]string{"HSRUN_PORT": "1", "HSRUN_DATABASE_URL": "postgresql://x", "HSRUN_PROXY_URL": "http://p", "HSRUN_FLASHRANK_CACHE": "/c"}
	envOf := func(name string) (*proc.Profile, []string) {
		p, err := proc.LoadProfile(filepath.Join(repoRoot, "harness/profiles"), name)
		if err != nil {
			t.Fatal(err)
		}
		env, err := p.Expand(vars)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(env)
		return p, env
	}
	fake, fakeEnv := envOf("exact-fake")
	retain, retainEnv := envOf("exact-retain")
	if !slices.Equal(fakeEnv, retainEnv) {
		t.Fatalf("server env differs:\n%v\n%v", fakeEnv, retainEnv)
	}
	if fake.Meta("UPSTREAM") != "fake" || retain.Meta("UPSTREAM") != "" || fake.Meta("SQL_LOG") != "all" {
		t.Fatalf("meta: %v", fake.Vals)
	}
}

func TestStartServes(t *testing.T) {
	run, err := Start(Options{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = run.Close() }()
	resp, err := http.Post(run.URL+"/chat/completions", "application/json",
		bytes.NewReader(chatBody(t, []map[string]any{{"role": "user", "content": "Say 'ok'"}}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

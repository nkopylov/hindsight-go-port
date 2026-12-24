package embeddings

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings/dimension"
	"github.com/nkopylov/hindsight-go-port/internal/googleauth"
	"github.com/nkopylov/hindsight-go-port/internal/harness/hosted"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

var hostedGoldenPath = filepath.Join(repoRoot, "testdata", "embeddings", "hosted.json")

// hostedArgs is teiArgs with the names of the request headers to compare.
type hostedArgs struct {
	teiArgs
	Headers []string `json:"headers"`
}

var (
	aiohttpHeaders = []string{"authorization", "content-type", "user-agent", "accept"}
	sdkHeaders     = []string{"authorization", "content-type", "x-goog-api-key", "x-goog-user-project", "x-server-timeout"}
)

// hostedError names the errors whose text is not Python's the way scripted.py does.
func hostedError(err error, sdk bool, url string) []string {
	var ae *remote.AnswerError
	var se *remote.StatusError
	switch {
	case errors.As(err, new(*config.Error)):
		return []string{"ValueError", err.Error()}
	case errors.As(err, new(*dimension.ResponseError)), errors.As(err, &ae) && ae.Class != "RuntimeError":
		return []string{"malformed", ""}
	case sdk && errors.As(err, &se):
		return []string{"HTTP", strconv.Itoa(se.Code)}
	case sdk && (errors.As(err, new(*remote.TransportError)) || errors.As(err, new(*googleauth.Error))):
		return []string{"HTTP", "transport"}
	}
	return pyError(err, url)
}

type hostedTraces struct {
	teiTraces
	sdk bool
}

func (r *hostedTraces) RecordEmbeddingCall(ctx context.Context, c CallRecord) {
	r.teiTraces.RecordEmbeddingCall(ctx, c)
	if c.Err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.rows[len(r.rows)-1].(map[string]any)["error"] = hostedError(c.Err, r.sdk, "")[0]
	}
}

func (a hostedArgs) run(t testing.TB) any {
	var mu sync.Mutex
	requests, tokens := []any{}, []any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok := hosted.Token(w, r); tok != nil {
			mu.Lock()
			defer mu.Unlock()
			tokens = append(tokens, tok)
			return
		}
		body, _ := io.ReadAll(r.Body)
		headers := map[string]string{}
		for _, h := range a.Headers {
			if v := r.Header.Get(h); v != "" {
				headers[h] = v
			}
		}
		got := map[string]any{"method": r.Method, "path": r.URL.Path, "headers": headers, "body": string(body)}
		hosted.Origin(r, got)
		mu.Lock()
		reply := a.Replies[min(len(requests), len(a.Replies)-1)]
		requests = append(requests, got)
		mu.Unlock()
		if reply.Close {
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = c.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if reply.Status != 0 {
			w.WriteHeader(reply.Status)
		}
		_, _ = io.WriteString(w, reply.Body)
	}))
	defer srv.Close()

	environ := hosted.Env(t, a.Env, srv.URL)
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "GOOGLE_APPLICATION_CREDENTIALS="); ok {
			t.(*testing.T).Setenv("GOOGLE_APPLICATION_CREDENTIALS", v)
			hosted.RedirectSignIn(t, srv)
		}
	}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	c, err := FromConfig(&cfg.Static, environ)
	if err != nil {
		var ce *config.Error
		if !errors.As(err, &ce) {
			t.Fatal(err)
		}
		return map[string]any{"create_error": []string{"ValueError", err.Error()}}
	}
	sleeps := []float64{}
	sleep := func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d.Round(time.Microsecond).Seconds())
		return nil
	}
	sdk := false
	for _, side := range []*Client{c, c.Query} {
		switch {
		case side == nil:
		case side.Hosted != nil:
			h := side.Hosted
			h.http.Transport = hosted.Redirect{URL: srv.URL}
			h.retry.Sleep, h.retry.Jitter = sleep, func() float64 { return 1 }
			at := time.Unix(0, 0)
			h.retry.Now = func() time.Time { return at }
			sdk = sdk || h.Provider == "cohere" || h.Provider == "google"
		case side.Backend != nil:
			side.Backend.Client = &http.Client{Transport: hosted.Redirect{URL: srv.URL}}
		}
	}
	traces := &hostedTraces{teiTraces: teiTraces{rows: []any{}}, sdk: sdk}
	c.Recorder = traces
	ctx := context.Background()
	out := map[string]any{}
	calls := []any{}
	todo := a.Calls
	if err := c.Initialize(ctx); err != nil {
		out["init_error"] = hostedError(err, sdk, srv.URL)
		todo = nil
	} else {
		out["model_id"] = c.ModelID()
	}
	for _, call := range todo {
		res := map[string]any{}
		vecs, err := c.Embed(ctx, call.Texts, InputType(call.InputType))
		used := c
		if call.InputType == "query" && c.Query != nil {
			used = c.Query
		}
		if vecs == nil {
			vecs = [][]float64{}
		}
		res["vectors"] = vecs
		if err != nil {
			res = map[string]any{"error": hostedError(err, sdk, srv.URL)}
		}
		if c.Query == nil {
			res["down"] = used.Down()
		}
		calls = append(calls, res)
	}
	mu.Lock()
	defer mu.Unlock()
	out["calls"], out["requests"], out["sleeps"], out["traces"] = calls, requests, sleeps, traces.rows
	if len(tokens) > 0 {
		out["tokens"] = tokens
	}
	return out
}

func hostedEnv(provider string, extra ...string) map[string]string {
	env := map[string]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER": provider, "HINDSIGHT_API_EMBEDDINGS_MAX_CONCURRENT_REQUESTS": "1"}
	for i := 0; i < len(extra); i += 2 {
		k := extra[i]
		if !strings.HasPrefix(k, "GOOGLE_") && !strings.HasPrefix(k, "CO_") && !strings.HasPrefix(k, "HINDSIGHT_") && !strings.HasPrefix(k, "ZEROENTROPY_API") {
			k = "HINDSIGHT_API_EMBEDDINGS_" + k
		}
		env[k] = extra[i+1]
	}
	return env
}

// answers writes the answers of one API.
type answers struct {
	name    string
	env     []string
	headers []string
	// vectors is a 2xx answer with these JSON vectors.
	vectors func(vs ...string) string
	probes  bool
}

func joinVectors(before, each, after string) func(...string) string {
	return func(vs ...string) string {
		out := make([]string, len(vs))
		for i, v := range vs {
			out[i] = strings.NewReplacer("%v", v, "%i", strconv.Itoa(i)).Replace(each)
		}
		return before + strings.Join(out, ", ") + after
	}
}

var (
	openaiVectors = joinVectors(`{"data": [`, `{"index": %i, "embedding": %v}`, `]}`)
	cohereVectors = joinVectors(`{"id": "x", "texts": [], "embeddings": [`, `%v`, `], "meta": {"billed_units": {"input_tokens": 3}}}`)
	hostedAPIs    = []answers{
		{"cohere", []string{"COHERE_API_KEY", "k", "COHERE_MODEL", "m", "COHERE_BASE_URL", "{url}"}, sdkHeaders, cohereVectors, true},
		{"cohere", []string{"COHERE_API_KEY", "k", "COHERE_OUTPUT_DIMENSIONS", "2"}, sdkHeaders,
			joinVectors(`{"id": "x", "embeddings": {"float": [`, `%v`, `]}, "meta": {"billed_units": {"input_tokens": 2}}}`), false},
		{"google", []string{"GEMINI_API_KEY", "k"}, sdkHeaders, joinVectors(`{"embeddings": [`, `{"values": %v}`, `]}`), true},
		{"google", []string{"VERTEXAI_PROJECT_ID", "p", "VERTEXAI_SERVICE_ACCOUNT_KEY", "{service_account}", "GEMINI_MODEL", "text-embedding-005"}, sdkHeaders,
			joinVectors(`{"predictions": [`, `{"embeddings": {"values": %v}}`, `]}`), true},
		{"litellm", []string{"LITELLM_API_BASE", "{url}/"}, aiohttpHeaders, openaiVectors, true},
		{"litellm", []string{"LITELLM_API_BASE", "{url}", "LITELLM_API_KEY", "k", "LITELLM_DIMENSIONS", "2"}, aiohttpHeaders, openaiVectors, false},
		{"nvidia", []string{"NVIDIA_API_KEY", "k", "NVIDIA_BASE_URL", "{url}/v1/", "NVIDIA_DIMENSIONS", "2"}, aiohttpHeaders, openaiVectors, false},
		{"zeroentropy", []string{"ZEROENTROPY_API_KEY", "k"}, aiohttpHeaders, joinVectors(`{"results": [`, `{"embedding": %v}`, `]}`), false},
	}
)

func (p answers) args(replies []teiReply, calls []teiCall, extra ...string) hostedArgs {
	return hostedArgs{teiArgs{Env: hostedEnv(p.name, append(append([]string{}, p.env...), extra...)...), Replies: replies, Calls: calls}, p.headers}
}

func hostedGoldenArgs() map[string]hostedArgs {
	doc := func(texts ...string) teiCall {
		return teiCall{Texts: append([]string{}, texts...), InputType: "document"}
	}
	query := func(texts ...string) teiCall { return teiCall{Texts: append([]string{}, texts...), InputType: "query"} }
	status := func(code int) teiReply {
		return teiReply{Status: code, Body: `{"error": {"code": ` + strconv.Itoa(code) + `, "message": "no"}, "message": "no"}`}
	}
	both := []teiCall{doc("Anna \"1\" 🧠", "Привет\n"), query("where?"), doc()}
	out := map[string]hostedArgs{}
	for i, p := range hostedAPIs {
		id := p.name + strconv.Itoa(i)
		ok := func(vs ...string) teiReply { return teiReply{Body: p.vectors(vs...)} }
		start := func(rs ...teiReply) []teiReply {
			if p.probes {
				return append([]teiReply{ok("[0.5, 0.25]")}, rs...)
			}
			return rs
		}
		two, one := ok("[3, 4]", "[0, -0.125]"), ok("[1e-3, 2]")
		out[id] = p.args(start(two, one), both)
		out[id+"_prefixes_ignored_or_sent"] = p.args(start(two, one), both, "QUERY_PREFIX", "query: ", "PASSAGE_PREFIX", "passage: ", "MAX_INPUT_TOKENS", "6")
		out[id+"_retries"] = p.args(start(status(429), status(503), two, status(500), one), both)
		out[id+"_exhausted"] = p.args(start(status(500)), both[:1], "MAX_RETRIES", "2")
		out[id+"_400"] = p.args(start(status(400), one), both[:2])
		out[id+"_too_few"] = p.args(start(one), both[:1])
		out[id+"_wrong_dimension"] = p.args(start(ok("[1, 2, 3]", "[1, 2, 3]")), []teiCall{both[0], both[0]})
		out[id+"_not_json"] = p.args(start(teiReply{Body: "<html>"}), both[:1])
		if p.name != "google" {
			out[id+"_not_object"] = p.args(start(teiReply{Body: `"x"`}), both[:1])
			out[id+"_disconnected"] = p.args(start(teiReply{Close: true}, two), both[:1])
			out[id+"_empty_object"] = p.args(start(teiReply{Body: `{}`}), both[:1])
		}
		if p.probes {
			out[id+"_start_down"] = p.args([]teiReply{status(503)}, both)
			out[id+"_start_401"] = p.args([]teiReply{status(401)}, both)
			out[id+"_start_retried"] = p.args([]teiReply{status(429), ok("[0.5, 0.25]"), two, one}, both)
			if p.name != "cohere" {
				out[id+"_start_no_vector"] = p.args([]teiReply{ok()}, both)
			}
		}
	}
	gemini, vertex := hostedAPIs[2], hostedAPIs[3]
	geminiOK := teiReply{Body: gemini.vectors("[3, 4]")}
	vertexOK := teiReply{Body: vertex.vectors("[3, 4]")}
	contentOK := teiReply{Body: `{"embedding": {"values": [3, 4]}}`}
	maps.Copy(out, map[string]hostedArgs{
		"cohere_known_model":      hostedAPIs[0].args([]teiReply{{Body: cohereVectors("[1, 2]")}}, []teiCall{doc("a")}, "COHERE_MODEL", "embed-english-light-v3.0"),
		"cohere_slash":            hostedAPIs[0].args([]teiReply{{Body: cohereVectors("[1, 2]")}}, []teiCall{doc("a")}, "COHERE_BASE_URL", "{url}/co/"),
		"cohere_default_url":      hostedAPIs[0].args([]teiReply{{Body: cohereVectors("[1, 2]")}}, []teiCall{doc("a")}, "COHERE_BASE_URL", ""),
		"gemini_ipv4":             gemini.args([]teiReply{geminiOK}, []teiCall{doc("a")}, "GEMINI_FORCE_IPV4", "true", "GEMINI_MODEL", "models/x"),
		"gemini_base_url":         gemini.args([]teiReply{geminiOK}, []teiCall{doc("a")}, "GOOGLE_GEMINI_BASE_URL", "{url}/base/", "GEMINI_MODEL", "gemini-embedding-2"),
		"gemini_batches":          gemini.args([]teiReply{geminiOK}, []teiCall{doc("a", "b")}, "GEMINI_BATCH_SIZE", "1"),
		"gemini_zero_vector":      gemini.args([]teiReply{{Body: gemini.vectors("[0, 0]")}}, []teiCall{doc("a")}),
		"vertex_001":              vertex.args([]teiReply{vertexOK}, []teiCall{doc("a")}, "GEMINI_MODEL", "google/gemini-embedding-001"),
		"vertex_content":          vertex.args([]teiReply{contentOK}, []teiCall{doc("a", "b"), query("q")}, "GEMINI_MODEL", "gemini-embedding-2", "VERTEXAI_REGION", "global"),
		"vertex_content_maas":     vertex.args([]teiReply{contentOK}, []teiCall{doc("a")}, "GEMINI_MODEL", "intfloat/e5-maas", "VERTEXAI_REGION", "eu", "GEMINI_OUTPUT_DIMENSIONALITY", "2"),
		"vertex_model_path":       vertex.args([]teiReply{vertexOK}, []teiCall{doc("a")}, "GEMINI_MODEL", "projects/o/locations/us/endpoints/7", "VERTEXAI_REGION", "us"),
		"vertex_base_url":         vertex.args([]teiReply{vertexOK}, []teiCall{doc("a")}, "GOOGLE_VERTEX_BASE_URL", "{url}/base"),
		"vertex_adc":              vertex.args([]teiReply{vertexOK}, []teiCall{doc("a")}, "VERTEXAI_SERVICE_ACCOUNT_KEY", "", "GOOGLE_APPLICATION_CREDENTIALS", "{adc}"),
		"vertex_adc_key_file":     vertex.args([]teiReply{vertexOK}, []teiCall{doc("a")}, "VERTEXAI_SERVICE_ACCOUNT_KEY", "", "GOOGLE_APPLICATION_CREDENTIALS", "{service_account}"),
		"litellm_no_data":         hostedAPIs[5].args([]teiReply{{Body: `{"data": [{"embedding": [1, 2]}]}`}}, []teiCall{doc("a")}),
		"nvidia_unsorted":         hostedAPIs[6].args([]teiReply{{Body: `{"data": [{"index": 1, "embedding": [1, 2]}, {"index": 0, "embedding": [3, 4]}]}`}}, both[:1]),
		"zeroentropy_base64":      hostedAPIs[7].args([]teiReply{{Body: hostedAPIs[7].vectors(`"AAAAPwAAgD4="`)}}, []teiCall{doc("a")}, "ZEROENTROPY_ENCODING_FORMAT", "base64", "ZEROENTROPY_LATENCY", "fast"),
		"zeroentropy_bad_base64":  hostedAPIs[7].args([]teiReply{{Body: hostedAPIs[7].vectors(`"AAAAPwA="`)}}, []teiCall{doc("a")}),
		"zeroentropy_dimensions":  hostedAPIs[7].args([]teiReply{}, []teiCall{}, "ZEROENTROPY_DIMENSIONS", "100"),
		"zeroentropy_url_batches": hostedAPIs[7].args([]teiReply{{Body: hostedAPIs[7].vectors("[1, 2]")}}, []teiCall{doc("a", "b")}, "ZEROENTROPY_BASE_URL", "{url}/z/", "ZEROENTROPY_BATCH_SIZE", "1"),
		"split_openai_api": {teiArgs{Env: hostedEnv("nvidia", "NVIDIA_API_KEY", "k", "NVIDIA_DIMENSIONS", "2", "NVIDIA_BASE_URL", "{url}/passage",
			"HINDSIGHT_API_QUERY_EMBEDDINGS_NVIDIA_BASE_URL", "{url}/query", "HINDSIGHT_API_QUERY_EMBEDDINGS_NVIDIA_MODEL", "small",
			"HINDSIGHT_API_QUERY_EMBEDDINGS_MAX_INPUT_TOKENS", "2"),
			Replies: []teiReply{{Body: openaiVectors("[1, 2]")}}, Calls: []teiCall{doc("one two three four"), query("one two three four")}}, aiohttpHeaders},
		"split_passage": {teiArgs{Env: hostedEnv("litellm", "LITELLM_API_BASE", "{url}/main", "QUERY_PREFIX", "q: ",
			"HINDSIGHT_API_PASSAGE_EMBEDDINGS_PROVIDER", "nvidia", "HINDSIGHT_API_PASSAGE_EMBEDDINGS_NVIDIA_API_KEY", "k",
			"HINDSIGHT_API_PASSAGE_EMBEDDINGS_NVIDIA_DIMENSIONS", "2", "HINDSIGHT_API_PASSAGE_EMBEDDINGS_NVIDIA_BASE_URL", "{url}/passage"),
			Replies: []teiReply{{Body: openaiVectors("[1, 2]")}}, Calls: []teiCall{doc("a"), query("b")}}, aiohttpHeaders},
		"split_mismatch": {teiArgs{Env: hostedEnv("nvidia", "NVIDIA_API_KEY", "k", "NVIDIA_DIMENSIONS", "2", "NVIDIA_BASE_URL", "{url}",
			"HINDSIGHT_API_QUERY_EMBEDDINGS_PROVIDER", "litellm", "HINDSIGHT_API_QUERY_EMBEDDINGS_LITELLM_API_BASE", "{url}"),
			Replies: []teiReply{{Body: openaiVectors("[1, 2, 3]")}}, Calls: []teiCall{doc("a")}}, aiohttpHeaders},
		"requesty":  {teiArgs{Env: hostedEnv("requesty", "HINDSIGHT_API_REQUESTY_API_KEY", "k", "OPENAI_EXTRA_BODY", `{"user": "u"}`, "MAX_RETRIES", "0"), Replies: []teiReply{{Body: openaiVectors(`"AAAAPwAAgD4="`)}}, Calls: []teiCall{doc("a"), query("b")}}, []string{"authorization", "content-type"}},
		"hindsight": {teiArgs{Env: hostedEnv("hindsight", "HINDSIGHT_API_KEY", "k", "OPENAI_EXTRA_BODY", `{"user": "u"}`, "OPENAI_DIMENSIONS", "9", "QUERY_PREFIX", "q: ", "MAX_RETRIES", "0"), Replies: []teiReply{{Body: openaiVectors(`"AAAAPwAAgD4="`)}}, Calls: []teiCall{doc("a"), query("b")}}, []string{"authorization", "content-type"}},
	})
	out["hindsight"].Env["HINDSIGHT_API_EMBEDDINGS_HINDSIGHT_API_KEY"] = "k"
	for _, p := range []string{"cohere", "google", "nvidia", "zeroentropy", "requesty"} {
		out[p+"_no_key"] = hostedArgs{teiArgs{Env: hostedEnv(p), Replies: []teiReply{status(500)}, Calls: []teiCall{}}, aiohttpHeaders}
	}
	return out
}

// dropDown removes the health note of split clients: Python keeps one per side.
func dropDown(v any) any {
	for _, c := range v.(map[string]any)["calls"].([]any) {
		delete(c.(map[string]any), "down")
	}
	return v
}

// TestGoldenHosted: requests, vectors, errors, backoff sleeps, sign-ins, model id and trace rows equal
// what 1.4.0's classes did against the same scripted answers.
func TestGoldenHosted(t *testing.T) {
	cases := hostedGoldenArgs()
	if *updateTEI {
		oracletest.Cases(t)
		pool := oracletest.Pool(t, oracle.Options{})
		want := map[string]json.RawMessage{}
		for name, a := range cases {
			var raw json.RawMessage
			if err := pool.CallInto(context.Background(), "embeddings.tei_remote", a, &raw); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			want[name] = raw
		}
		b, err := json.MarshalIndent(want, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(hostedGoldenPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(hostedGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(cases) {
		t.Errorf("%d goldens for %d cases", len(want), len(cases))
	}
	for name, a := range cases {
		t.Run(name, func(t *testing.T) {
			w := want[name]
			if strings.HasPrefix(name, "split") {
				w = dropDown(w)
			}
			if got := normalizeJSON(t, a.run(t)); !reflect.DeepEqual(got, w) {
				g, _ := json.Marshal(got)
				p, _ := json.Marshal(w)
				t.Errorf("go\n%s\npython\n%s", g, p)
			}
		})
	}
}

// genHostedArgs draws one API, its settings, answers and calls. A dropped connection stays out for the
// vendor SDKs, which retry it by themselves; empty texts and vectors of unequal length for google, where
// Python fails on its own side.
func genHostedArgs(r *rand.Rand, apis []answers) hostedArgs {
	p := apis[r.IntN(len(apis))]
	sdk := p.name == "cohere" || p.name == "google"
	vector := func() string {
		if p.name != "google" && r.IntN(12) == 0 {
			return []string{"[]", "[1]", "[0, 0]"}[r.IntN(3)]
		}
		return "[" + strconv.FormatFloat((r.Float64()-0.5)*4, 'g', -1, 64) + ", " + strconv.Itoa(r.IntN(5)-2) + "]"
	}
	var replies []teiReply
	if p.probes {
		replies = append(replies, teiReply{Body: p.vectors("[0.5, 0.25]")})
	}
	for range 1 + r.IntN(8) {
		switch n := r.IntN(8); {
		case n == 0:
			replies = append(replies, teiReply{Status: []int{400, 401, 408, 409, 413, 422, 425, 429, 500, 502, 503}[r.IntN(11)], Body: `{"message": "no"}`})
		case n == 1 && !sdk:
			replies = append(replies, teiReply{Close: true})
		default:
			vs := make([]string, 1+r.IntN(3))
			for i := range vs {
				vs[i] = vector()
			}
			replies = append(replies, teiReply{Body: p.vectors(vs...)})
		}
	}
	var calls []teiCall
	for range 1 + r.IntN(4) {
		texts := make([]string, r.IntN(4))
		for i := range texts {
			texts[i] = genTEIText(r)
			if p.name == "google" {
				texts[i] = "x" + texts[i]
			}
		}
		calls = append(calls, teiCall{Texts: texts, InputType: []string{"document", "query"}[r.IntN(2)]})
	}
	var extra []string
	if r.IntN(3) == 0 {
		extra = append(extra, "MAX_INPUT_TOKENS", strconv.Itoa(1+r.IntN(6)))
	}
	if r.IntN(3) == 0 {
		extra = append(extra, "QUERY_PREFIX", "query: ")
	}
	if r.IntN(3) == 0 {
		extra = append(extra, "MAX_RETRIES", strconv.Itoa(r.IntN(3)))
	}
	if name := map[string]string{"google": "GEMINI", "nvidia": "NVIDIA", "zeroentropy": "ZEROENTROPY"}[p.name]; name != "" && r.IntN(2) == 0 {
		extra = append(extra, name+"_BATCH_SIZE", strconv.Itoa(1+r.IntN(3)))
	}
	return p.args(replies, calls, extra...)
}

// TestOracleHosted plays random settings, answers and calls on both sides.
func TestOracleHosted(t *testing.T) {
	n := min(oracletest.Cases(t), 1500)
	r := oracletest.Rand(t)
	pool := oracletest.Pool(t, oracle.Options{})
	var sdks map[string]string
	if err := pool.CallInto(context.Background(), "embeddings.sdk_versions", map[string]any{}, &sdks); err != nil {
		t.Fatal(err)
	}
	apis := hostedAPIs
	if sdks["cohere"] != "5.20.1" || sdks["google-genai"] != "2.18.1" {
		t.Logf("without cohere and google: %v are not the versions of the official image", sdks)
		apis = slices.DeleteFunc(slices.Clone(apis), func(p answers) bool { return p.name == "cohere" || p.name == "google" })
	}
	cases := make([]oracletest.Case, n)
	for i := range cases {
		a := genHostedArgs(r, apis)
		cases[i] = oracletest.Case{Fn: "embeddings.tei_remote", Args: a, Want: func() any { return a.run(t) }}
	}
	oracletest.Run(t, pool, cases)
}

func TestCohereSDKBaseURL(t *testing.T) {
	environ := []string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=cohere", "HINDSIGHT_API_COHERE_API_KEY=k", "CO_API_URL=http://gw/co/"}
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	c, err := FromConfig(&cfg.Static, environ)
	if err != nil || c.Hosted.url != "http://gw/co/v1/embed" {
		t.Errorf("%v %+v", err, c)
	}
}

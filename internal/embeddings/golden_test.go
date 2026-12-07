package embeddings

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

var repoRoot = filepath.Join("..", "..")

var (
	goldenTexts = []string{"Anna started at Siemens in Munich.", "Вчера Маша записалась к стоматологу на 14 ноября."}
	goldenLong  = strings.Repeat("Мама 👨‍👩‍👧 сказала: ужин в 19:00, приходи вовремя. ", 900)
)

const goldenFakeBase = "http://127.0.0.1:18080/v1"

type goldenRequest struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

type goldenCase struct {
	Kind  string                     `json:"kind"`
	Case  string                     `json:"case"`
	Env   map[string]string          `json:"env"`
	Files map[string]json.RawMessage `json:"files"`
}

// recorder answers every request the way the P2.4 generator's fake upstream does (zero vectors of
// 1536 dimensions, base64) and keeps the requests.
type recorder struct {
	mu   sync.Mutex
	reqs []goldenRequest
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	h := map[string]string{}
	for k, v := range req.Header {
		k = strings.ToLower(k)
		if k == "authorization" {
			h[k] = "Bearer <key>"
			continue
		}
		h[k] = v[0]
	}
	r.mu.Lock()
	r.reqs = append(r.reqs, goldenRequest{Method: req.Method, URL: req.URL.String(), Headers: h, Body: body})
	r.mu.Unlock()
	var in struct {
		Input []string `json:"input"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	vec := base64.StdEncoding.EncodeToString(make([]byte, 4*1536))
	data := make([]string, len(in.Input))
	for i := range in.Input {
		data[i] = fmt.Sprintf(`{"object":"embedding","index":%d,"embedding":"%s"}`, i, vec)
	}
	out := `{"object":"list","data":[` + strings.Join(data, ",") + `],"model":"m","usage":{"prompt_tokens":1,"total_tokens":1}}`
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(out)), Request: req}, nil
}

func (r *recorder) take() []goldenRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.reqs
	r.reqs = nil
	return out
}

func loadGoldenCases(t *testing.T) []goldenCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "testdata", "requests", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var all []goldenCase
	if err := json.Unmarshal(data, &all); err != nil {
		t.Fatal(err)
	}
	var out []goldenCase
	for _, c := range all {
		if c.Kind == "embeddings" {
			out = append(out, c)
		}
	}
	if len(out) != 3 {
		t.Fatalf("%d embeddings cases in index.json, want 3", len(out))
	}
	return out
}

func goldenEnv(c goldenCase) []string {
	env := []string{"HINDSIGHT_API_LLM_API_KEY=dummy"}
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := c.Env[k]
		if k == "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL" {
			v = goldenFakeBase
		}
		env = append(env, k+"="+v)
	}
	return env
}

// The requests of startup, a two-text batch, the ping probe, an over-long text and a 101-text
// split equal the P2.4 goldens (URL, headers, JCS of the body), and the model id equals
// embedding_model_id() of each case.
func TestRequestGolden(t *testing.T) {
	var modelIDs map[string]string
	data, err := os.ReadFile(filepath.Join(repoRoot, "testdata", "requests", "embeddings", "model-id.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &modelIDs); err != nil {
		t.Fatal(err)
	}
	for _, gc := range loadGoldenCases(t) {
		t.Run(gc.Case, func(t *testing.T) {
			cfg, err := config.Load(goldenEnv(gc))
			if err != nil {
				t.Fatal(err)
			}
			c, err := FromConfig(&cfg.Static, nil)
			if err != nil {
				t.Fatal(err)
			}
			rec := &recorder{}
			c.Backend.Client = &http.Client{Transport: rec}
			ctx := context.Background()
			type step struct {
				name string
				reqs []goldenRequest
			}
			var steps []step
			if err := c.Initialize(ctx); err != nil {
				t.Fatal(err)
			}
			if r := rec.take(); len(r) > 0 {
				steps = append(steps, step{"startup-probe", r})
			}
			for _, s := range []struct {
				name  string
				texts []string
			}{{"batch", goldenTexts}, {"ping", []string{"ping"}}, {"truncate", []string{goldenLong}}} {
				if _, err := c.Embed(ctx, s.texts, Document); err != nil {
					t.Fatalf("%s: %v", s.name, err)
				}
				steps = append(steps, step{s.name, rec.take()})
			}
			if gc.Case == "harness" {
				texts := make([]string, 101)
				for i := range texts {
					texts[i] = fmt.Sprintf("text number %d", i)
				}
				if _, err := c.Embed(ctx, texts, Document); err != nil {
					t.Fatal(err)
				}
				reqs := rec.take()
				first := func(r goldenRequest) int {
					var b struct{ Input []string }
					_ = json.Unmarshal(r.Body, &b)
					return slices.Index(texts, b.Input[0])
				}
				sort.SliceStable(reqs, func(i, j int) bool { return first(reqs[i]) < first(reqs[j]) })
				for i, r := range reqs {
					steps = append(steps, step{fmt.Sprintf("split-%d", i+1), []goldenRequest{r}})
				}
			}

			var names []string
			for i, s := range steps {
				if len(s.reqs) != 1 {
					t.Fatalf("%s: %d requests, want 1", s.name, len(s.reqs))
				}
				name := fmt.Sprintf("%02d-%s.json", i+1, s.name)
				names = append(names, name)
				compareGolden(t, filepath.Join(repoRoot, "testdata", "requests", "embeddings", gc.Case, name), s.reqs[0])
			}
			var want []string
			for k := range gc.Files {
				want = append(want, k)
			}
			slices.Sort(want)
			if !slices.Equal(names, want) {
				t.Errorf("steps %v, golden files %v", names, want)
			}
			if got := c.ModelID(); got != modelIDs[gc.Case] {
				t.Errorf("model id %q, want %q", got, modelIDs[gc.Case])
			}
		})
	}
}

func compareGolden(t *testing.T, path string, got goldenRequest) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want goldenRequest
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(path)
	if got.Method != want.Method || got.URL != want.URL {
		t.Errorf("%s: %s %s, want %s %s", name, got.Method, got.URL, want.Method, want.URL)
	}
	if fmt.Sprint(got.Headers) != fmt.Sprint(want.Headers) {
		t.Errorf("%s: headers %v, want %v", name, got.Headers, want.Headers)
	}
	g, err := jcs.Canonicalize(got.Body)
	if err != nil {
		t.Fatal(err)
	}
	w, err := jcs.Canonicalize(want.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(g, w) {
		t.Errorf("%s: body (JCS)\n got: %.600s\nwant: %.600s", name, g, w)
	}
}

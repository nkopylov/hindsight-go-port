package gemini

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var testdata = filepath.Join("..", "..", "..", "testdata")

func readJSON(t *testing.T, path ...string) any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{testdata}, path...)...))
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, raw)
}

// Every operation's request and the scripted failures equal the reference's: request bytes,
// sleeps, trace records, usage, results and errors. The tool turns (tools-*) are checked in
// internal/llm.
func TestGoldenCall(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(testdata, "llm", "gemini", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		if strings.HasPrefix(name, "tools-") {
			continue
		}
		n++
		t.Run(name, func(t *testing.T) {
			g := readJSON(t, "llm", "gemini", name+".json")
			for _, d := range differences(t, runCall(t, get(g, "args").(*pyjson.OrderedMap)), get(g, "want")) {
				t.Error(d)
			}
		})
	}
	if n < 30 {
		t.Fatalf("%d goldens; run tools/goldens/gemini.py", n)
	}
}

type capture struct {
	url  string
	body []byte
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.url = r.Method + " " + r.URL.String()
	var err error
	if c.body, err = io.ReadAll(r.Body); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
		Body: io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"{\"facts\": []}"}]},"finishReason":"STOP"}]}`))}, nil
}

// The provider built from each Gemini case's environment sends the P2.4 goldens: the extraction,
// its two re-asks and the startup probe, with and without safety settings.
func TestRequestGolden(t *testing.T) {
	var cases int
	for _, c := range readJSON(t, "requests", "index.json").([]any) {
		env := get(c, "env")
		if get(c, "kind") != "chat" || get(env, "HINDSIGHT_API_LLM_PROVIDER") != Provider {
			continue
		}
		cases++
		name := get(c, "case").(string)
		t.Run(name, func(t *testing.T) {
			t.Setenv(baseURLEnv, "")
			vars := []string{"HINDSIGHT_API_LLM_API_KEY=dummy"}
			for k, v := range env.(*pyjson.OrderedMap).All() {
				vars = append(vars, k+"="+v.(string))
			}
			slices.Sort(vars)
			cfg, err := config.Load(vars)
			if err != nil {
				t.Fatal(err)
			}
			o, err := OptionsFromConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			l, err := New(o)
			if err != nil {
				t.Fatal(err)
			}
			up := &capture{}
			l.Client = &http.Client{Transport: up}
			compare := func(step string) {
				t.Helper()
				want := readJSON(t, "requests", "chat", name, step+".json")
				if w := get(want, "method").(string) + " " + get(want, "url").(string); up.url != w {
					t.Errorf("%s: %s, want %s", step, up.url, w)
				}
				a, err := jcs.Canonicalize(up.body)
				if err != nil {
					t.Fatal(err)
				}
				b, err := jcs.Canonicalize([]byte(dumps(t, get(want, "body"))))
				if err != nil {
					t.Fatal(err)
				}
				if string(a) != string(b) {
					t.Errorf("%s: body differs\n got %.3000s\nwant %.3000s", step, a, b)
				}
			}
			format := formatOf(t, object("kind", "retain"))
			n := cfg.Static.RetainMaxCompletionTokens
			for _, step := range []string{"01-extract", "02-reask-envelope", "03-reask-shape"} {
				var in struct {
					Body struct{ Messages []llm.Message }
				}
				raw, err := os.ReadFile(filepath.Join(testdata, "requests", "chat", "openrouter-reasoning-strict", step+".json"))
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					t.Fatal(err)
				}
				if _, err := l.Call(context.Background(), llm.CallParams{Messages: in.Body.Messages, ResponseFormat: format,
					MaxCompletionTokens: &n, Temperature: cfg.Static.LLMTemperatureRetain, Scope: "retain_extract_facts", SkipValidation: true}); err != nil {
					t.Fatal(err)
				}
				compare(step)
			}
			if err := l.VerifyConnection(context.Background()); err != nil {
				t.Fatal(err)
			}
			compare("04-probe")
		})
	}
	if cases != 2 {
		t.Fatalf("%d Gemini cases in testdata/requests/index.json, want 2", cases)
	}
}

func TestOptions(t *testing.T) {
	extra := func(kv ...any) *pyjson.OrderedMap { return object(kv...) }
	for name, c := range map[string]struct {
		o    Options
		want string
	}{
		"no key":          {Options{Model: "m"}, "Gemini provider requires api_key"},
		"no model":        {Options{APIKey: "k"}, "model is required."},
		"model traversal": {Options{APIKey: "k", Model: "../x"}, "invalid model parameter."},
		"unknown setting": {Options{APIKey: "k", Model: "m", ExtraBody: extra("provider", extra())}, `"provider" is not a generation setting`},
		"wrong type":      {Options{APIKey: "k", Model: "m", ExtraBody: extra("seed", "x")}, `"seed" has an unsupported value`},
		"thinking field":  {Options{APIKey: "k", Model: "m", ExtraBody: extra("thinking_config", extra("depth", int64(1)))}, `"thinking_config" has an unsupported value`},
	} {
		if _, err := New(c.o); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", name, err, c.want)
		}
	}
}

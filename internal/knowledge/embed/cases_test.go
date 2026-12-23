//go:build oracle

package embed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type doc struct {
	Modality    kb.Modality `json:"modality"`
	Text        *string     `json:"text,omitempty"`
	Data        []byte      `json:"data,omitempty"`
	MIME        string      `json:"mime,omitempty"`
	Title       *string     `json:"title,omitempty"`
	Tags        []string    `json:"tags,omitempty"`
	ImageTokens *int        `json:"image_tokens,omitempty"`
}

type query struct {
	Text  *string `json:"text,omitempty"`
	Image []byte  `json:"image,omitempty"`
	Video []byte  `json:"video,omitempty"`
}

type call struct {
	Docs  []doc  `json:"docs,omitzero"`
	Query *query `json:"query,omitempty"`
}

type embedCase struct {
	env    map[string]string // {url} and {key} stand for the stub and its service account file
	memory bool
	plan   plan
	calls  []call
}

type result struct {
	CreateError []string     `json:"create_error"`
	Provider    string       `json:"provider"`
	Model       string       `json:"model"`
	Modalities  []string     `json:"modalities"`
	Calls       []callResult `json:"calls"`
}

type callResult struct {
	Vectors   [][]float64 `json:"vectors"`
	Error     []string    `json:"error"`
	Dimension int         `json:"dimension"`
	Sleeps    []float64   `json:"sleeps"`
}

var words = []string{"red car", "Keys expire.", "Ключи 🔑", "a \"quoted\"\nline", "東京タワー", " ", "x", "\u2028sep", "tab\there", "<tag> & more"}

func pick[T any](r *rand.Rand, l ...T) T { return l[r.IntN(len(l))] }

func genText(r *rand.Rand) string {
	n := r.IntN(4)
	if r.IntN(6) == 0 {
		n = r.IntN(400)
	}
	out := make([]string, n)
	for i := range out {
		out[i] = pick(r, words...)
	}
	return strings.Join(out, " ")
}

func genBytes(r *rand.Rand, kind string) []byte {
	head := map[string]string{"png": "\x89PNG\r\n\x1a\n", "jpeg": "\xff\xd8\xff\xe0", "webp": "RIFF1234WEBP", "riff": "RIFF1234WAVE", "mp4": "\x00\x00\x00\x18ftypmp42", "short": "R"}[kind]
	b := []byte(head)
	for range r.IntN(20) {
		b = append(b, byte(r.UintN(256)))
	}
	return b
}

func genDoc(r *rand.Rand, provider string) doc {
	d := doc{Modality: kb.Text}
	if r.IntN(2) == 0 && provider != "text" || r.IntN(60) == 0 {
		d.Modality = pick(r, kb.Image, kb.Image, kb.Image, kb.Image, kb.Image, kb.Image, kb.Video)
	}
	if r.IntN(2) == 0 {
		d.Title = ptr(pick(r, "", "report", "машина 🚗", "a|b"))
	}
	if r.IntN(2) == 0 {
		for range r.IntN(3) {
			d.Tags = append(d.Tags, pick(r, "vehicle", "крас", "a, b", ""))
		}
	}
	switch d.Modality {
	case kb.Text:
		if r.IntN(12) != 0 {
			d.Text = ptr(genText(r))
		}
	case kb.Image:
		kind := pick(r, "png", "jpeg", "webp")
		d.Data, d.MIME = genBytes(r, kind), "image/"+kind
		if r.IntN(3) == 0 {
			d.ImageTokens = ptr(pick(r, 0, 70, 280, 1120))
		}
	default:
		d.Data, d.MIME = genBytes(r, "mp4"), "video/mp4"
	}
	return d
}

func genQuery(r *rand.Rand, provider string) *query {
	q := &query{}
	if r.IntN(6) != 0 {
		q.Text = ptr(genText(r))
	}
	if provider != "text" || r.IntN(10) == 0 {
		if r.IntN(3) == 0 {
			q.Image = genBytes(r, pick(r, "png", "jpeg", "webp", "riff", "short"))
		}
		if r.IntN(4) == 0 {
			q.Video = genBytes(r, "mp4")
		}
	}
	return q
}

var badBodies = []string{"GOOD", "", "null", "[]", "{}", "5", "not json", `"text"`, `{"data": null}`, `{"data": 5}`, `{"data": "ab"}`, `{"data": []}`, `{"data": {"a": 1}}`,
	`{"data": [{"embedding": [1.0]}]}`, `{"data": [{"index": 0}]}`, `{"data": [null]}`, `{"data": [[1]]}`, `{"data": [{"index": 0, "embedding": null}]}`,
	`{"data": [{"index": 0, "embedding": "ab"}]}`, `{"data": [{"index": 0, "embedding": 5}]}`, `{"data": [{"index": 0, "embedding": [1.0, null]}]}`,
	`{"data": [{"index": 0, "embedding": [[1.0]]}]}`, `{"data": [{"index": 0, "embedding": [{}]}]}`, `{"data": [{"index": 0, "embedding": [true, 2]}]}`,
	`{"data": [{"index": "b", "embedding": [1]}, {"index": 0, "embedding": [1]}]}`, `{"data": [{"index": null, "embedding": [1]}, {"index": null, "embedding": [1]}]}`,
	`{"data": [{"index": 0.5, "embedding": [1.5, 2]}]}`, `{"data": [{"index": 0, "embedding": []}]}`, `{"data": [{"index": 0, "embedding": [NaN]}]}`,
	`{"embeddings": null}`, `{"embeddings": []}`, `{"embeddings": {}}`, `{"embeddings": {"float": null}}`, `{"embeddings": {"float": 5}}`, `{"embeddings": {"float": "ab"}}`,
	`{"embeddings": {"float": [[1.0]]}}`, `{"embeddings": {"float": [null]}}`, `{"embeddings": {"float": [["a"]]}}`, `{"embeddings": [{"values": [1.0, 2]}]}`,
	`{"embeddings": [{"values": null}]}`, `{"embeddings": [{}]}`, `{"embedding": {}}`, `{"embedding": {"values": [3, 4]}}`, `{"embedding": null}`}

func genPlan(r *rand.Rand, provider string) plan {
	switch r.IntN(10) {
	case 0, 1, 2, 3:
		body := pick(r, `{"error": {"message": "quota", "status": "RESOURCE_EXHAUSTED", "code": 429}}`, `{"message": "it's \"bad\"", "status": "NOPE"}`,
			"plain ошибка", strings.Repeat("длинный ", 100), "", `[{"error": {"status": "X"}}]`, `{"error": null}`[:0]+`{"detail": [1, 2.5, null, true]}`)
		return plan{Status: pick(r, 400, 401, 404, 408, 409, 422, 425, 429, 429, 500, 502, 503, 503), Body: body, Times: 1 + r.IntN(7),
			ContentType: map[bool]string{true: "", false: "text/plain"}[strings.HasPrefix(body, "{") || strings.HasPrefix(body, "[")]}
	case 4:
		if provider == "gemini" || provider == "vertex" {
			return plan{Status: 503, Body: "{}", Times: 1}
		}
		return plan{Close: true, Times: 1 + r.IntN(7)}
	case 5, 6, 7:
		return plan{Body: pick(r, badBodies...), Times: 9,
			ContentType: pick(r, "", "", "", "", "text/html", "Application/JSON; charset=utf-8", "application/problem+json", "application/octet-stream")}
	}
	return plan{}
}

func genCase(r *rand.Rand, provider string) embedCase {
	c := embedCase{plan: genPlan(r, provider), env: map[string]string{
		"HINDSIGHT_API_LLM_API_KEY": "k", "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER": provider, "HINDSIGHT_API_RERANKER_PROVIDER": "rrf",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL": "{url}/memory", "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL": "mem",
	}}
	set := func(name, value string) { c.env["HINDSIGHT_API_"+name] = value }
	set("KB_EMBEDDINGS_API_KEY", pick(r, "k1", "k1", "k1", ""))
	if r.IntN(3) == 0 {
		set("KB_EMBEDDINGS_DIMENSIONS", pick(r, "0", "512", "768", ""))
	}
	if r.IntN(2) == 0 {
		set("KB_EMBEDDINGS_BATCH_SIZE", pick(r, "0", "1", "2", "3", "200"))
	}
	if r.IntN(3) == 0 {
		set("KB_EMBEDDINGS_MAX_IN_FLIGHT", pick(r, "0", "1", "2"))
	}
	if r.IntN(3) != 0 || provider == "openai" && r.IntN(12) != 0 {
		set("KB_EMBEDDINGS_MODEL", pick(r, "m", "my-model", "emb", "модель"))
	}
	base := pick(r, "{url}/v1", "{url}/v1/", "{url}/v1//")
	switch provider {
	case "openai":
		if r.IntN(12) != 0 {
			set("KB_EMBEDDINGS_BASE_URL", base)
		}
		if r.IntN(2) == 0 {
			set("KB_EMBEDDINGS_MODALITIES", pick(r, "text", "image", "text,image,video", "Video,IMAGE", "image, video", "video", ""))
		}
	case "voyage":
		set("KB_EMBEDDINGS_BASE_URL", base)
		if r.IntN(2) == 0 {
			c.env["VOYAGE_API_KEY"] = "vk"
		}
	case "cohere":
		set("KB_EMBEDDINGS_BASE_URL", base)
		if r.IntN(2) == 0 {
			set("EMBEDDINGS_COHERE_API_KEY", "ck")
		}
	case "gemini":
		c.env["GOOGLE_GEMINI_BASE_URL"] = "{url}"
		set("LLM_PROVIDER", "openai")
		if r.IntN(2) == 0 {
			set("EMBEDDINGS_GEMINI_API_KEY", " gk ")
		}
		if r.IntN(3) == 0 {
			c.env[pick(r, "GOOGLE_API_KEY", "GEMINI_API_KEY")] = "envkey"
		}
		set("KB_EMBEDDINGS_MODEL", pick(r, "", "", "gemini-embedding-2", "models/gemini-embedding-2", "gemini-embedding-001"))
	case "vertex":
		c.env["GOOGLE_VERTEX_BASE_URL"] = "{url}"
		if r.IntN(12) != 0 {
			set("EMBEDDINGS_VERTEXAI_PROJECT_ID", "proj")
		}
		if r.IntN(2) == 0 {
			set("EMBEDDINGS_VERTEXAI_REGION", pick(r, "europe-west4", "global", "us"))
		}
		set("EMBEDDINGS_VERTEXAI_SERVICE_ACCOUNT_KEY", "{key}")
		set("KB_EMBEDDINGS_MODEL", pick(r, "", "", "gemini-embedding-2", "google/gemini-embedding-2", "gemini-embedding-001", "text-embedding-005"))
		if m := c.env["HINDSIGHT_API_KB_EMBEDDINGS_MODEL"]; m == "" || strings.HasSuffix(m, "-2") {
			set("KB_EMBEDDINGS_BATCH_SIZE", "1") // Google's client refuses more; the port sends one each
		}
	case "text":
		c.memory = true
		c.plan = plan{}
		if r.IntN(3) == 0 {
			set("QUERY_EMBEDDINGS_PROVIDER", "tei")
			set("QUERY_EMBEDDINGS_TEI_URL", "{url}/tei")
		}
		if r.IntN(4) != 0 {
			side := pick(r, "tei", "openai", "litellm", "nvidia", "zeroentropy-")
			side = strings.TrimSuffix(side, "-")
			if side == "zeroentropy" {
				side = "tei"
			}
			set("KB_TEXT_EMBEDDINGS_PROVIDER", side)
			for k, v := range map[string]string{"TEI_URL": "{url}/tei", "OPENAI_BASE_URL": "{url}/own", "OPENAI_API_KEY": "ok", "OPENAI_MODEL": "own-model",
				"LITELLM_API_BASE": "{url}/lite", "NVIDIA_BASE_URL": "{url}/nv", "NVIDIA_API_KEY": "nk"} {
				if strings.HasPrefix(k, strings.ToUpper(side)) {
					set("KB_TEXT_EMBEDDINGS_"+k, v)
				}
			}
			if r.IntN(3) == 0 {
				set("KB_TEXT_EMBEDDINGS_"+pick(r, "QUERY_PREFIX", "PASSAGE_PREFIX"), "pre: ")
			}
		}
	}
	for range 1 + r.IntN(3) {
		if r.IntN(3) == 0 {
			c.calls = append(c.calls, call{Query: genQuery(r, provider)})
			continue
		}
		docs := make([]doc, r.IntN(12))
		if r.IntN(10) == 0 && provider != "gemini" {
			docs = make([]doc, 90+r.IntN(40))
		}
		for i := range docs {
			docs[i] = genDoc(r, provider)
		}
		c.calls = append(c.calls, call{Docs: docs})
	}
	if c.plan != (plan{}) {
		// One request of the last call carries the mark, so a failure has one cause.
		last := &c.calls[len(c.calls)-1]
		if q := last.Query; q != nil {
			q.Text = ptr(failMark + deref(q.Text))
			if provider == "openai" {
				q.Video = nil
			}
		} else {
			d := doc{Modality: kb.Text, Text: ptr(failMark)}
			last.Docs = append(last.Docs, d)
		}
	}
	return c
}

func (c embedCase) environ(url, key string) map[string]string {
	out := map[string]string{}
	for k, v := range c.env {
		out[k] = strings.NewReplacer("{url}", url, "{key}", key).Replace(v)
	}
	return out
}

func pyError(err error) []string {
	var um *kb.UnsupportedModalityError
	if errors.As(err, &um) {
		return []string{"UnsupportedModalityError", um.Msg}
	}
	return []string{pyerrors.Class(err), pyerrors.Str(err)}
}

// play runs a case the way knowledge.embed of tools/pyoracle does.
func (c embedCase) play(t *testing.T, env map[string]string) result {
	ctx := context.Background()
	var environ []string
	for k, v := range env {
		environ = append(environ, k+"="+v)
	}
	slices.Sort(environ)
	cfg, err := config.Load(environ)
	if err != nil {
		t.Fatalf("%v: %v", environ, err)
	}
	var memory *embeddings.Client
	if c.memory {
		if memory, err = embeddings.Open(ctx, &cfg.Static, environ); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(&cfg.Static, environ, memory)
	if err != nil {
		return result{CreateError: pyError(err)}
	}
	var mu sync.Mutex
	var sleeps []float64
	if r := remoteOf(e); r != nil {
		r.retry.Jitter = func() float64 { return 1 }
		r.retry.Now = func() time.Time { return time.Time{} }
		r.retry.Sleep = func(_ context.Context, d time.Duration) error {
			mu.Lock()
			defer mu.Unlock()
			sleeps = append(sleeps, d.Round(time.Microsecond).Seconds())
			return nil
		}
	}
	out := result{Provider: e.Provider(), Model: e.Model(), Calls: []callResult{}}
	for m := range e.Modalities() {
		out.Modalities = append(out.Modalities, string(m))
	}
	slices.Sort(out.Modalities)
	for _, cl := range c.calls {
		var res callResult
		if cl.Query != nil {
			var v []float64
			v, err = e.EmbedQuery(ctx, kb.QueryInput(*cl.Query))
			res.Vectors = [][]float64{v}
		} else {
			items := make([]kb.Input, len(cl.Docs))
			for i, d := range cl.Docs {
				items[i] = kb.Input{Modality: d.Modality, Text: d.Text, Data: d.Data, MIME: d.MIME, Title: d.Title, Tags: d.Tags, ImageTokens: d.ImageTokens}
			}
			res.Vectors, err = e.EmbedDocuments(ctx, items)
		}
		if err != nil {
			res.Vectors, res.Error = nil, pyError(err)
		}
		if r := remoteOf(e); r != nil {
			res.Dimension = int(r.dimension.Load())
		} else if tx, ok := e.(*text); ok {
			if tx.ready {
				res.Dimension = tx.client.Dimension()
			}
		} else {
			res.Dimension, _ = e.Dimension(ctx)
		}
		mu.Lock()
		slices.Sort(sleeps)
		res.Sleeps, sleeps = sleeps, nil
		mu.Unlock()
		out.Calls = append(out.Calls, res)
	}
	return out
}

func remoteOf(e kb.Embedder) *remoteAPI {
	switch x := e.(type) {
	case *openai:
		return x.remoteAPI
	case *voyage:
		return x.remoteAPI
	case *cohere:
		return x.remoteAPI
	}
	return nil
}

var malformedClasses = []string{"ValidationError", "KeyError", "TypeError", "AttributeError", "JSONDecodeError", "IndexError", "UnknownApiResponseError"}

// sameError compares classes and texts. The texts of a JSON parser, of a socket and of an answer Google's client cannot
// read are not the port's.
func sameError(provider string, py, g []string) bool {
	if len(py) == 0 || len(g) == 0 {
		return len(py) == len(g)
	}
	if (provider == "gemini" || provider == "vertex") && slices.Contains(malformedClasses, py[0]) {
		return slices.Contains(malformedClasses, g[0])
	}
	if py[0] == "JSONDecodeError" {
		return slices.Contains(malformedClasses, g[0]) || g[0] == "RuntimeError" // orjson refuses a NaN anywhere
	}
	if py[0] != g[0] {
		return false
	}
	return py[1] == g[1]
}

// compareResults returns the first difference. Requests beside a failed one depend on timing, so then only those with
// the mark count.
func compareResults(c embedCase, py, g result, pyReqs, goReqs []seen) error {
	if !sameError("", py.CreateError, g.CreateError) || py.Provider != g.Provider || py.Model != g.Model || !slices.Equal(py.Modalities, g.Modalities) {
		return fmt.Errorf("embedder\npython %+v\ngo     %+v", py, g)
	}
	if len(py.Calls) != len(g.Calls) {
		return errors.New("calls")
	}
	failed := false
	for i, p := range py.Calls {
		v := g.Calls[i]
		if len(p.Error) > 0 && len(v.Error) > 0 {
			failed = true
		}
		if py.Provider == "openai" && len(p.Error) > 0 && len(v.Error) > 0 && v.Error[0] == "UnsupportedModalityError" {
			return nil // the port refuses the batch before it sends a part of it
		}
		if !sameError(py.Provider, p.Error, v.Error) || p.Dimension != v.Dimension && len(p.Error) == 0 || !slices.EqualFunc(p.Vectors, v.Vectors, slices.Equal[[]float64]) || !slices.Equal(p.Sleeps, v.Sleeps) {
			return fmt.Errorf("call %d\npython %+v\ngo     %+v", i, p, v)
		}
	}
	if failed {
		unmarked := func(s seen) bool { return !strings.Contains(s.Body, failMark) }
		pyReqs, goReqs = slices.DeleteFunc(slices.Clone(pyReqs), unmarked), slices.DeleteFunc(slices.Clone(goReqs), unmarked)
	}
	pb, _ := json.Marshal(pyReqs)
	gb, _ := json.Marshal(goReqs)
	if string(pb) != string(gb) {
		return fmt.Errorf("requests\npython %.3000s\ngo     %.3000s", pb, gb)
	}
	return nil
}

var testedProviders = []string{"openai", "voyage", "cohere", "gemini", "vertex", "text"}

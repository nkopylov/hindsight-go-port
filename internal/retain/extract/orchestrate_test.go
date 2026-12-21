package extract

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type noBankConfig struct{}

func (noBankConfig) GetOrLoad(context.Context, string, func(context.Context) ([]byte, error)) ([]byte, error) {
	return nil, nil
}
func (noBankConfig) Invalidate(context.Context, string) {}

func settingsForEnv(t testing.TB, env map[string]string) Settings {
	t.Helper()
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	environ := make([]string, 0, len(keys))
	for _, k := range keys {
		environ = append(environ, k+"="+env[k])
	}
	cfg, err := config.Parse(environ)
	if err != nil {
		t.Fatalf("config %v: %v", env, err)
	}
	r := configresolver.New(cfg, nil, fq.Names{})
	r.Cache = noBankConfig{}
	res, err := r.Resolve(context.Background(), "b", true)
	if err != nil {
		t.Fatal(err)
	}
	s, err := SettingsFrom(res.Static, res.Get)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// byMarker answers each call by the first marker found in its user message.
type byMarker struct {
	mu      sync.Mutex
	answers map[string]func() (llm.Result, error)
	order   []string
	calls   int
}

func (b *byMarker) Call(_ context.Context, r llm.Request) (llm.Result, error) {
	user := r.Messages[len(r.Messages)-1].Content
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	for _, m := range b.order {
		if strings.Contains(user, m) {
			return b.answers[m]()
		}
	}
	return llm.Result{}, errors.New("no scripted answer")
}

func factsReply(in int64, texts ...string) func() (llm.Result, error) {
	return func() (llm.Result, error) {
		l := []any{}
		for _, s := range texts {
			l = append(l, omap("what", s, "fact_kind", "conversation", "fact_type", "world", "entities", []any{}))
		}
		return llm.Result{Content: omap("facts", l), Usage: llm.TokenUsage{InputTokens: in, OutputTokens: 1, TotalTokens: in + 1}}, nil
	}
}

func omap(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func fail(err error) func() (llm.Result, error) {
	return func() (llm.Result, error) { return llm.Result{}, err }
}

func extractor(t *testing.T, b *byMarker, env map[string]string) *Extractor {
	t.Helper()
	return &Extractor{LLM: b, Provider: "fake", Model: "fake-model", Settings: settingsForEnv(t, env)}
}

func factTexts(r Result) []string {
	out := []string{}
	for _, f := range r.Facts {
		out = append(out, f.FactText)
	}
	return out
}

type callerFunc func(user string) (llm.Result, error)

func (f callerFunc) Call(_ context.Context, r llm.Request) (llm.Result, error) {
	return f(r.Messages[len(r.Messages)-1].Content)
}

func TestFromContentsAutoSplit(t *testing.T) {
	text := "FIRSTHALF " + strings.Repeat("Alpha words go here. ", 20) + strings.Repeat("Beta words go here. ", 20) + "LASTHALF"
	answer := callerFunc(func(user string) (llm.Result, error) {
		switch first, last := strings.Contains(user, "FIRSTHALF"), strings.Contains(user, "LASTHALF"); {
		case first && last:
			return fail(&llm.OutputTooLongError{Msg: "too long"})()
		case first:
			return factsReply(3, "a1", "a2")()
		case last:
			return factsReply(5, "b1")()
		}
		return llm.Result{}, errors.New("no scripted answer")
	})
	x := &Extractor{LLM: answer, Provider: "fake", Model: "fake-model", Settings: settingsForEnv(t, nil)}
	res, err := x.FromContents(context.Background(), []Content{{Content: text, Metadata: pyjson.NewOrderedMap()}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(factTexts(res), ","); got != "a1,a2,b1" {
		t.Fatalf("facts %q", got)
	}
	if res.Usage.InputTokens != 8 || len(res.Chunks) != 1 || res.Chunks[0].FactCount != 3 {
		t.Fatalf("usage %+v chunks %+v", res.Usage, res.Chunks)
	}
}

// TestAutoSplitKeepsCausalTargets: after a split a cause still points at the fact of its own half.
func TestAutoSplitKeepsCausalTargets(t *testing.T) {
	text := "FIRSTHALF " + strings.Repeat("Alpha words go here. ", 20) + strings.Repeat("Beta words go here. ", 20) + "LASTHALF"
	fact := func(what string, targets ...any) any {
		rels := []any{}
		for _, i := range targets {
			rels = append(rels, omap("target_index", i, "relation_type", "caused_by"))
		}
		return omap("what", what, "fact_kind", "conversation", "fact_type", "world", "entities", []any{}, "causal_relations", rels)
	}
	reply := func(facts ...any) (llm.Result, error) {
		return llm.Result{Content: omap("facts", facts)}, nil
	}
	answer := callerFunc(func(user string) (llm.Result, error) {
		switch first, last := strings.Contains(user, "FIRSTHALF"), strings.Contains(user, "LASTHALF"); {
		case first && last:
			return llm.Result{}, &llm.OutputTooLongError{Msg: "too long"}
		case first:
			return reply(fact("a0"), fact("a1", int64(0)))
		}
		return reply(fact("b0"), fact("b1"), fact("b2", int64(0), int64(1)))
	})
	x := &Extractor{LLM: answer, Provider: "fake", Model: "fake-model",
		Settings: settingsForEnv(t, map[string]string{"HINDSIGHT_API_RETAIN_EXTRACT_CAUSAL_LINKS": "true"})}
	res, err := x.FromContents(context.Background(), []Content{{Content: text, Metadata: pyjson.NewOrderedMap()}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range res.Facts {
		for _, r := range f.CausalRelations {
			got = append(got, f.FactText+"<-"+res.Facts[r.TargetFactIndex].FactText)
		}
	}
	if s := strings.Join(got, " "); s != "a1<-a0 b2<-b0 b2<-b1" {
		t.Fatalf("causes %q", s)
	}
}

func TestFromContentsTooSmallToSplit(t *testing.T) {
	b := &byMarker{order: []string{"tiny"}, answers: map[string]func() (llm.Result, error){"tiny": fail(&llm.OutputTooLongError{Msg: "x"})}}
	_, err := extractor(t, b, nil).FromContents(context.Background(), []Content{{Content: "tiny text", Metadata: pyjson.NewOrderedMap()}})
	var e *Error
	if !errors.As(err, &e) || e.Class != "RuntimeError" || !strings.Contains(e.Msg, "chunk 1/1 (9 chars) exceeded the output token limit") {
		t.Fatalf("err %v", err)
	}
}

func TestFromContentsFailureClassification(t *testing.T) {
	env := map[string]string{"HINDSIGHT_API_RETAIN_CHUNK_SIZE": "1000"}
	long := func(m string) string { return m + " " + strings.Repeat("filler sentence here. ", 30) }
	text := long("CHUNKA") + "\n\n" + long("CHUNKB")
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		a, b  error
		class string
		want  string
	}{
		{"quota", &llm.RateLimitResetError{RetryAt: t0, Msg: "q1"}, &llm.RateLimitResetError{RetryAt: t0.Add(time.Hour), Msg: "q2"},
			"ProviderRateLimitResetError", "Fact extraction deferred by provider quota: 2/2 chunks failed. First failures: chunk 0: ProviderRateLimitResetError: q1, chunk 1: ProviderRateLimitResetError: q2. Provider detail: q1"},
		{"auth", &llm.StatusError{Status: 401, Class: "AuthenticationError", Msg: "nope"}, &llm.RateLimitResetError{RetryAt: t0, Msg: "q"},
			"", "Fact extraction rejected by provider authentication: 1 of 2 failed chunks (2 total) got HTTP 401/403"},
		{"runtime", errors.New("boom"), nil, "RuntimeError", "Fact extraction failed: 1/2 chunks failed. First failures: chunk 0: "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := &byMarker{order: []string{"CHUNKA", "CHUNKB"}, answers: map[string]func() (llm.Result, error){
				"CHUNKA": fail(c.a), "CHUNKB": factsReply(1, "ok")}}
			if c.b != nil {
				b.answers["CHUNKB"] = fail(c.b)
			}
			_, err := extractor(t, b, env).FromContents(context.Background(), []Content{{Content: text, Metadata: pyjson.NewOrderedMap()}})
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("err %v", err)
			}
			if c.class != "" && PyClassName(err) != c.class {
				t.Fatalf("class %s", PyClassName(err))
			}
			if c.name == "quota" {
				var q *llm.RateLimitResetError
				if !errors.As(err, &q) || !q.RetryAt.Equal(t0.Add(time.Hour)) {
					t.Fatalf("retry_at %v", err)
				}
			}
		})
	}
}

func TestFromContentsFirstContentErrorWins(t *testing.T) {
	b := &byMarker{order: []string{"FIRST", "SECOND"}, answers: map[string]func() (llm.Result, error){
		"FIRST":  fail(errors.New("first")),
		"SECOND": fail(&llm.StatusError{Status: 403, Class: "PermissionDeniedError", Msg: "second"}),
	}}
	_, err := extractor(t, b, nil).FromContents(context.Background(), []Content{
		{Content: "FIRST", Metadata: pyjson.NewOrderedMap()}, {Content: "SECOND", Metadata: pyjson.NewOrderedMap()}})
	if err == nil || PyClassName(err) != "RuntimeError" || !strings.Contains(err.Error(), "first") {
		t.Fatalf("err %v (%s)", err, PyClassName(err))
	}
}

func TestFromContentsNoLLMPaths(t *testing.T) {
	b := &byMarker{}
	res, err := extractor(t, b, nil).FromContents(context.Background(), nil)
	if err != nil || len(res.Facts) != 0 {
		t.Fatalf("empty: %v %+v", err, res)
	}
	x := extractor(t, b, map[string]string{"HINDSIGHT_API_RETAIN_EXTRACTION_MODE": "chunks"})
	res, err = x.FromContents(context.Background(), []Content{{Content: "Alice met Bob.", Metadata: pyjson.NewOrderedMap()}})
	if err != nil || len(res.Facts) != 1 || res.Facts[0].FactText != "Alice met Bob." {
		t.Fatalf("chunks: %v %+v", err, res.Facts)
	}
	x.Settings.Mode, x.Settings.BatchEnabled = "concise", true
	if _, err := x.FromContents(context.Background(), []Content{{Content: "x", Metadata: pyjson.NewOrderedMap()}}); !errors.Is(err, ErrBatchAPI) {
		t.Fatalf("batch: %v", err)
	}
	if b.calls != 0 {
		t.Fatalf("%d LLM calls", b.calls)
	}
}

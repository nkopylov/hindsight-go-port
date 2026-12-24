package decision

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const (
	// downCooldown is how long an endpoint is not asked after a request failed through all its retries.
	downCooldown = 30 * time.Second
	// maxRequestBytes keeps a request without a token limit below the 2 MB body limit of Hindsight Inference.
	maxRequestBytes     = 1_800_000
	defaultMaxQuestions = 700
	inferenceURL        = "https://inference.hindsight.ai"
	pluginHeader        = "X-Hindsight-Decision-Model"
)

// RefusedError is a provider that refused to answer.
type RefusedError struct{ Msg string }

func (e *RefusedError) Error() string   { return e.Msg }
func (e *RefusedError) PyClass() string { return "DecisionRefusedError" }

// UnavailableError is a request that was not sent because the endpoint is marked down.
type UnavailableError struct{ Msg string }

func (e *UnavailableError) Error() string   { return e.Msg }
func (e *UnavailableError) PyClass() string { return "DecisionModelUnavailableError" }
func (e *UnavailableError) StatusCode() int { return http.StatusServiceUnavailable }

// PluginError is a self-hosted endpoint that serves the model without its plugin.
type PluginError struct{ Msg string }

func (e *PluginError) Error() string   { return e.Msg }
func (e *PluginError) PyClass() string { return "NotServedByPluginError" }

// overflowed reports a request the endpoint refused as longer than its context window.
func overflowed(err error) bool {
	var se *remote.StatusError
	return errors.As(err, &se) && (se.Code == 400 || se.Code == 422) &&
		(strings.Contains(se.Body, "max_tokens_exceeded") || strings.Contains(se.Body, "context limit"))
}

// Recorder writes the call log's row of each request.
type Recorder interface {
	RecordDecisionCall(ctx context.Context, c llm.CallRecord, request any)
}

// Model is the client of one decision model, safe for concurrent use.
type Model struct {
	Provider, Name, BaseURL string
	Timeout                 time.Duration
	Recorder                Recorder

	key          string
	vision       bool
	maxTokens    *int
	maxQuestions int
	enc          *tokenizer.Encoding
	bankHeader   bool
	retry        remote.Retry
	hc           *http.Client
	slots        chan struct{}

	mu         sync.Mutex
	downUntil  time.Time
	pluginOnce sync.Once
}

// New is the client for a resolved setup.
func New(s *config.StaticConfig, c *config.DecisionModel) (*Model, error) {
	enc, err := tokenizer.Get(s.TokenizerEncoding)
	if c.Tokenizer != "" {
		enc, err = tokenizer.GetModel(c.Tokenizer)
	}
	if err != nil {
		return nil, err
	}
	m := &Model{Provider: c.Provider, Name: c.Model, BaseURL: strings.TrimRight(c.BaseURL, "/"),
		Timeout: time.Duration(c.Timeout * float64(time.Second)), key: c.APIKey, vision: c.Vision, maxTokens: c.MaxRequestTokens,
		maxQuestions: defaultMaxQuestions, enc: enc, bankHeader: s.LLMSendBankAsUser || s.RerankerSendBankAsHeader,
		retry: remote.NewRetry(4, 0.5, 4, 15), slots: make(chan struct{}, c.MaxConcurrent)}
	if c.MaxQuestions != nil {
		m.maxQuestions = *c.MaxQuestions
	}
	m.hc = &http.Client{Transport: remote.Transport(m.Timeout)}
	return m, nil
}

// WithoutRetries is m for a caller that retries itself.
func (m *Model) WithoutRetries() *Model {
	m.retry.MaxRetries = 0
	return m
}

// Models are the decision models of the server's operations; nil for an operation without one.
type Models struct{ Recall, Reflect, Consolidation *Model }

// FromConfig builds the configured models, one per operation so that none takes the request slots of another.
func FromConfig(s *config.StaticConfig) (Models, error) {
	var out Models
	for _, o := range out.each() {
		c, err := s.DecisionModel(o.name)
		if err != nil {
			return Models{}, err
		}
		if c == nil {
			continue
		}
		m, err := New(s, c)
		if err != nil {
			return Models{}, err
		}
		*o.model = m
	}
	return out, nil
}

type operation struct {
	name  string
	model **Model
}

func (ms *Models) each() []operation {
	return []operation{{"recall", &ms.Recall}, {"reflect", &ms.Reflect}, {"consolidation", &ms.Consolidation}}
}

// SetRecorder writes the requests of all models to rec's call log.
func (ms *Models) SetRecorder(rec Recorder) {
	for _, o := range ms.each() {
		if *o.model != nil {
			(*o.model).Recorder = rec
		}
	}
}

// Log says at startup which operations ask a decision model.
func (ms *Models) Log() {
	if ms.Recall != nil {
		slog.Info("Reranker: replaced by the decision model in recall")
	}
	for _, o := range ms.each() {
		if m := *o.model; m != nil {
			slog.Info(fmt.Sprintf("Decision model (%s): provider=%s, model=%s", o.name, m.Provider, m.Name))
		}
	}
}

func dumps(v any, ascii bool) string {
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: ascii})
	if err != nil {
		panic(err)
	}
	return s
}

// Ask asks questions about state in one request. A request the endpoint finds longer than its window is asked again
// in two halves, until a single question is too long.
func (m *Model) Ask(ctx context.Context, scope string, state any, questions []Question) (*Answers, error) {
	return m.ask(ctx, scope, state, questions, nil)
}

func (m *Model) ask(ctx context.Context, scope string, state any, questions []Question, assets []asset) (*Answers, error) {
	a, err := remote.Do(ctx, m.retry, m.retry.Budget(), "decision_model:"+m.Provider, func() (*Answers, error) {
		return m.attempt(ctx, scope, state, questions, assets)
	})
	if err == nil {
		return a, nil
	}
	if m.showsDown(err) {
		m.mu.Lock()
		m.downUntil = clock.MonoNow().Add(downCooldown)
		m.mu.Unlock()
		msg := []rune(err.Error())
		slog.Warn(fmt.Sprintf("Decision model: request failed after its retries, not asking %s for %.0fs: %s",
			m.BaseURL, downCooldown.Seconds(), string(msg[:min(len(msg), 200)])))
	}
	if !overflowed(err) || len(questions) < 2 {
		return nil, err
	}
	slog.Warn(fmt.Sprintf("Decision model: %d questions overflowed the window, asking them in two halves", len(questions)))
	half := len(questions) / 2
	parts := [][]Question{questions[:half], questions[half:]}
	return m.askParts(ctx, len(parts), func(ctx context.Context, i int) (*Answers, error) {
		return m.ask(ctx, scope, state, parts[i], assets)
	})
}

func (m *Model) askParts(ctx context.Context, n int, ask func(context.Context, int) (*Answers, error)) (*Answers, error) {
	parts, err := parallel(ctx, n, ask)
	if err != nil {
		return nil, err
	}
	out := &Answers{}
	for _, p := range parts {
		out.add(p)
	}
	return out, nil
}

// parallel runs f for 0..n-1 at once and returns the results in order, or the first error, which ends the rest.
func parallel[T any](ctx context.Context, n int, f func(context.Context, int) (T, error)) ([]T, error) {
	out := make([]T, n)
	if n == 1 {
		v, err := f(ctx, 0)
		out[0] = v
		return out, err
	}
	ctx, cancelRest := context.WithCancel(ctx)
	defer cancelRest()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first error
	var down *UnavailableError
	for i := range n {
		wg.Go(func() {
			v, err := f(ctx, i)
			if err != nil {
				mu.Lock()
				defer mu.Unlock()
				// The request that marked the endpoint down names the failure, not one refused because of it.
				if first == nil || errors.As(first, &down) && !errors.As(err, &down) && !errors.Is(err, context.Canceled) {
					first = err
				}
				cancelRest()
				return
			}
			out[i] = v
		})
	}
	wg.Wait()
	return out, first
}

// showsDown: a failure through all retries that says the endpoint is down, not only busy.
func (m *Model) showsDown(err error) bool {
	if m.retry.MaxRetries == 0 || !remote.IsTransient(err) {
		return false
	}
	var se *remote.StatusError
	return !errors.As(err, &se) || se.Code != http.StatusTooManyRequests
}

func (m *Model) refuseIfDown() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if clock.MonoNow().Before(m.downUntil) {
		return &UnavailableError{Msg: fmt.Sprintf("decision model %s at %s is down, not asked until the cooldown ends", m.Provider, m.BaseURL)}
	}
	return nil
}

func (m *Model) attempt(ctx context.Context, scope string, state any, questions []Question, assets []asset) (*Answers, error) {
	if err := m.refuseIfDown(); err != nil {
		return nil, err
	}
	started := clock.MonoNow()
	asked := pyjson.NewOrderedMap()
	for i := range questions {
		asked.Set(questions[i].Key, questions[i].systemOne())
	}
	a, err := m.send(ctx, state, questions, asked, assets)
	var down *UnavailableError
	if m.Recorder != nil && !errors.As(err, &down) {
		request := pyjson.NewOrderedMap()
		request.Set("state", state)
		request.Set("questions", asked)
		if len(assets) > 0 {
			names := make([]string, len(assets))
			for i, p := range assets {
				names[i] = p.ref
			}
			slices.Sort(names)
			request.Set("assets", list(names))
		}
		c := llm.CallRecord{Provider: m.Provider, Model: m.Name, Scope: scope, Duration: clock.Since(started), Err: err}
		if err == nil {
			c.ResponseContent = a.traced()
			c.Usage.InputTokens = a.InputTokens
		}
		m.Recorder.RecordDecisionCall(ctx, c, request)
	}
	return a, err
}

func (m *Model) send(ctx context.Context, state any, questions []Question, asked *pyjson.OrderedMap, assets []asset) (*Answers, error) {
	header := http.Header{"Authorization": {"Bearer " + m.key}}
	body := pyjson.NewOrderedMap()
	body.Set("model", m.Name)
	path := "/v1/systemone"
	switch m.Provider {
	case "openai":
		path = "/v1/decisions"
		l := make([]any, len(questions))
		for i := range questions {
			l[i] = questions[i].openAI()
		}
		body.Set("input", textOf(state))
		body.Set("questions", l)
	case "gemini":
		path = "/v1beta/decisions"
		header = http.Header{"X-Goog-Api-Key": {m.key}}
		qs := pyjson.NewOrderedMap()
		for i := range questions {
			qs.Set(questions[i].Key, questions[i].gemini())
		}
		body.Set("input", textOf(state))
		body.Set("questions", qs)
	default:
		if m.Provider == "cloudflare" {
			path = "/@cf/cloudflare/" + m.Name
		}
		body.Set("state", state)
		body.Set("questions", asked)
		if len(assets) > 0 {
			header.Set("TypeSafe-Danger-Zone-Images", "true")
			as := pyjson.NewOrderedMap()
			for _, p := range assets {
				as.Set(p.ref, p.systemOne())
			}
			body.Set("assets", as)
		}
	}
	if m.bankHeader {
		if bank := bankOf(ctx); bank != "" {
			header.Set("X-Hindsight-Bank-Id", bank)
		}
	}
	answer, err := m.post(ctx, path, header, []byte(dumps(body, true)))
	if err != nil {
		return nil, err
	}
	v, err := remote.JSON(answer.Body)
	if err != nil {
		return nil, err
	}
	return readAnswers(m.Provider, v)
}

func bankOf(ctx context.Context) string {
	if tc := llm.TraceContextFrom(ctx); tc != nil && tc.BankID != nil {
		return *tc.BankID
	}
	if b := llm.BankIDFrom(ctx); b != nil {
		return *b
	}
	return ""
}

func (m *Model) post(ctx context.Context, path string, header http.Header, body []byte) (*remote.Answer, error) {
	select {
	case m.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-m.slots }()
	if err := m.refuseIfDown(); err != nil {
		return nil, err
	}
	a, err := remote.PostAnswer(ctx, m.hc, m.BaseURL+path, header, body, m.Timeout)
	var se *remote.StatusError
	switch {
	case err == nil:
		if err := m.checkPlugin(path, a.Status, a.Header); err != nil {
			return nil, err
		}
	case errors.As(err, &se):
		if perr := m.checkPlugin(path, se.Code, se.Header); perr != nil {
			return nil, perr
		}
	}
	return a, err
}

// checkPlugin refuses an answer of vLLM's own /v1/systemone, which a self-hosted model gives without its plugin.
func (m *Model) checkPlugin(path string, status int, h http.Header) error {
	if m.Provider != "hindsight" || path != "/v1/systemone" || m.BaseURL == inferenceURL || status >= 500 ||
		status == 401 || status == 403 || status == 429 || len(h.Values(pluginHeader)) > 0 {
		return nil
	}
	err := &PluginError{Msg: "Decision model at " + m.BaseURL + " is not served by hs-decide-1-flash's plugin: " +
		"vLLM's own /v1/systemone answered, which refuses most of Hindsight's requests and " +
		"answers in a format the model was not trained on. Start it with " +
		"`hindsight-decision serve <model folder>` (not plain `vllm serve`), or run the " +
		"images.hindsight.ai/hs-decide-1-flash image. A proxy in front of the plugin must pass " +
		"its x-hindsight-decision-model response header through."}
	m.pluginOnce.Do(func() { slog.Error(err.Msg) })
	return err
}

// AskAll asks questions in as many requests as it takes for each to fit the window. One failed request fails them all:
// an unanswered question is not a "no".
func (m *Model) AskAll(ctx context.Context, scope string, state any, questions []Question) (*Answers, error) {
	if len(questions) == 0 {
		return &Answers{}, nil
	}
	groups := m.split(state, questions)
	return m.askParts(ctx, len(groups), func(ctx context.Context, i int) (*Answers, error) {
		return m.ask(ctx, scope, state, groups[i], nil)
	})
}

// split groups questions so that each request fits the token limit, or the body size when there is none.
func (m *Model) split(state any, questions []Question) [][]Question {
	count, limit := m.enc.Count, maxRequestBytes
	if m.maxTokens == nil {
		count = func(s string) int { return len(s) }
	} else {
		limit = *m.maxTokens
	}
	body := pyjson.NewOrderedMap()
	body.Set("model", m.Name)
	body.Set("state", state)
	body.Set("questions", pyjson.NewOrderedMap())
	envelope := count(dumps(body, true))
	var groups [][]Question
	from, used := 0, envelope
	for i := range questions {
		one := pyjson.NewOrderedMap()
		one.Set(questions[i].Key, questions[i].systemOne())
		tokens := count(dumps(one, true))
		if i > from && (i-from >= m.maxQuestions || used+tokens > limit) {
			groups = append(groups, questions[from:i])
			from, used = i, envelope
		}
		used += tokens
	}
	return append(groups, questions[from:])
}

// Package embeddings embeds texts with the configured backend (OpenAI-compatible APIs, hosted APIs
// with a format of their own, a Text Embeddings Inference server, or a model inside the process):
// input-token cap, provider-sized batches with bounded fan-out, base64 float32
// answers, validation of every vector, the trace of each call and the backend health note that
// gates a retain before it spends LLM tokens.
package embeddings

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings/dimension"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/tei"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// InputType says whether texts are stored documents or recall queries.
type InputType string

const (
	Document InputType = "document"
	Query    InputType = "query"
)

// ScopePrefix starts the trace scope of an embedding call ("embedding_document", "embedding_query").
const ScopePrefix = "embedding_"

// QuotaDeferSeconds is how far an exhausted quota pushes the operation back.
const QuotaDeferSeconds = 900

// CallRecord is one embedding call as the trace receives it.
type CallRecord struct {
	Provider    string
	Model       string
	Scope       string
	Texts       []string // the request as traced: {"texts": Texts}, after the input-token cap
	InputCount  int
	InputTokens int
	Duration    time.Duration
	Err         error
}

// Recorder writes embedding calls next to the LLM calls (llm_requests).
type Recorder interface {
	RecordEmbeddingCall(ctx context.Context, r CallRecord)
}

// BatchError wraps any failure of an embedding call other than an exhausted quota.
type BatchError struct{ Err error }

func (e *BatchError) Error() string   { return "Failed to generate batch embeddings: " + e.Err.Error() }
func (e *BatchError) Unwrap() error   { return e.Err }
func (e *BatchError) PyClass() string { return "Exception" }

// ValidationError is a vector set the backend returned that retain cannot use.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string   { return e.Msg }
func (e *ValidationError) PyClass() string { return "RuntimeError" }

// UnavailableError: the backend is failing right now; raised before a retain spends LLM tokens.
type UnavailableError struct{ Err error }

func (e *UnavailableError) Error() string {
	return "embeddings backend is unreachable: " + e.Err.Error()
}
func (e *UnavailableError) Unwrap() error   { return e.Err }
func (e *UnavailableError) PyClass() string { return "EmbeddingsUnavailableError" }

// Client is the process-wide embeddings backend.
type Client struct {
	// Backend is the OpenAI-compatible endpoint; nil when TEI, Local or Hosted serves.
	Backend *dimension.Backend
	TEI     *TEIBackend
	Local   *LocalBackend
	Hosted  *HostedBackend
	// Query embeds the queries when that side is configured apart; nil when this client does.
	Query *Client

	BatchSize      int
	MaxConcurrent  int
	MaxInputTokens *int
	QueryPrefix    string
	PassagePrefix  string
	Encoding       *tokenizer.Encoding

	// SendBankAsUser tags each request with user=<bank id> when BankID finds one in the context.
	SendBankAsUser bool
	BankID         func(context.Context) string

	Recorder Recorder
	Clock    clock.Clock

	dim       int
	slotsOnce sync.Once
	slots     chan struct{}
	down      atomic.Bool
}

// FromConfig builds the client of HINDSIGHT_API_EMBEDDINGS_PROVIDER; Initialize settles the
// dimension before the first Embed.
func FromConfig(s *config.StaticConfig, environ []string) (*Client, error) {
	qs, err := config.QueryEmbeddings(environ)
	if err != nil {
		return nil, err
	}
	var query *Client
	if qs != nil {
		if query, err = oneSide(qs, environ); err != nil {
			return nil, err
		}
	}
	c, err := oneSide(s, environ)
	if err != nil {
		return nil, err
	}
	if query != nil {
		query.BankID = func(ctx context.Context) string {
			if c.BankID == nil {
				return ""
			}
			return c.BankID(ctx)
		}
		c.Query = query
	}
	return c, nil
}

func oneSide(s *config.StaticConfig, environ []string) (*Client, error) {
	provider := pyfmt.Lower(s.EmbeddingsProvider)
	switch provider {
	case "tei":
		return teiFromConfig(s)
	case "local":
		return localFromConfig(s)
	}
	if c, err := hostedFromConfig(s, provider, environ); c != nil || err != nil {
		return c, err
	}
	b, err := dimension.FromConfig(s, environ)
	if err != nil {
		return nil, err
	}
	name := tokenizer.EmbeddingEncoding(b.Model)
	if name == "" {
		name = s.TokenizerEncoding
	}
	enc, err := tokenizer.Get(name)
	if err != nil {
		return nil, err
	}
	return &Client{
		Backend:        b,
		BatchSize:      s.EmbeddingsOpenaiBatchSize,
		MaxConcurrent:  s.EmbeddingsMaxConcurrentRequests,
		MaxInputTokens: s.EmbeddingsMaxInputTokens,
		QueryPrefix:    s.EmbeddingsQueryPrefix,
		PassagePrefix:  s.EmbeddingsPassagePrefix,
		Encoding:       enc,
		SendBankAsUser: s.LLMSendBankAsUser,
		Clock:          clock.Real{},
	}, nil
}

func teiFromConfig(s *config.StaticConfig) (*Client, error) {
	if s.EmbeddingsTeiURL == nil || *s.EmbeddingsTeiURL == "" {
		return nil, &config.Error{Msg: "HINDSIGHT_API_EMBEDDINGS_TEI_URL is required when HINDSIGHT_API_EMBEDDINGS_PROVIDER is 'tei'"}
	}
	enc, err := tokenizer.Get(s.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	return &Client{
		TEI:            NewTEIBackend(*s.EmbeddingsTeiURL),
		BatchSize:      s.EmbeddingsTeiBatchSize,
		MaxConcurrent:  s.EmbeddingsMaxConcurrentRequests,
		MaxInputTokens: s.EmbeddingsMaxInputTokens,
		QueryPrefix:    s.EmbeddingsQueryPrefix,
		PassagePrefix:  s.EmbeddingsPassagePrefix,
		Encoding:       enc,
		Clock:          clock.Real{},
	}, nil
}

// FromSide builds the client of one embeddings side, s being what config.EmbeddingsSide returned.
func FromSide(s *config.StaticConfig, environ []string) (*Client, error) { return oneSide(s, environ) }

// Open is FromConfig followed by Initialize.
func Open(ctx context.Context, s *config.StaticConfig, environ []string) (*Client, error) {
	c, err := FromConfig(s, environ)
	if err != nil {
		return nil, err
	}
	if err := c.Initialize(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// Initialize determines the dimension: configured, known for the model, or probed with ["test"].
func (c *Client) Initialize(ctx context.Context) error {
	if c.dim != 0 {
		return nil
	}
	if c.Query != nil {
		if err := c.Query.Initialize(ctx); err != nil {
			return err
		}
	}
	var d int
	var err error
	switch {
	case c.Hosted != nil:
		d, err = c.Hosted.Dimension(ctx)
	case c.TEI != nil:
		d, err = c.TEI.Dimension(ctx)
	case c.Local != nil:
		d, err = c.Local.Dimension(ctx)
	default:
		d, err = c.Backend.Dimension(ctx)
	}
	if err != nil {
		return err
	}
	if d == 0 {
		return errors.New("Embeddings not initialized. Call initialize() first.") //nolint:staticcheck // ST1005: the text reaches callers
	}
	if q := c.Query; q != nil && q.dim != d {
		return &config.Error{Msg: fmt.Sprintf("Query embeddings (%s) produce %d-dim vectors but passage embeddings (%s) produce %d; "+
			"both sides must embed into the same vector space", q.ProviderName(), q.dim, c.ProviderName(), d)}
	}
	c.dim = d
	return nil
}

// ProviderName is the provider part of the model id; "openai" for every OpenAI-compatible API.
func (c *Client) ProviderName() string {
	if c.Hosted != nil {
		return c.Hosted.Provider
	}
	if c.TEI != nil {
		return "tei"
	}
	if c.Local != nil {
		return "local"
	}
	return c.Backend.ProviderName()
}

// Model is the configured model name; "" for tei, which serves whatever the server loaded.
func (c *Client) Model() string {
	if c.Hosted != nil {
		return c.Hosted.Model
	}
	if c.TEI != nil {
		return ""
	}
	if c.Local != nil {
		return c.Local.ModelName
	}
	return c.Backend.Model
}

// Dimension is the length of every vector the client returns.
func (c *Client) Dimension() int { return c.dim }

// ModelID is the value of the session setting hindsight.embedding_model.
func (c *Client) ModelID() string {
	return dimension.ModelID(c.ProviderName(), c.Model(), c.dim)
}

// Down reports the health note: the last real call failed with a transient error.
func (c *Client) Down() bool { return c.down.Load() }

// Embed returns one vector per text, in input order.
func (c *Client) Embed(ctx context.Context, texts []string, inputType InputType) ([][]float64, error) {
	if c.dim == 0 {
		return nil, errors.New("Embeddings not initialized. Call initialize() first.") //nolint:staticcheck // ST1005: the text reaches callers
	}
	recorder := c.Recorder
	if inputType == Query && c.Query != nil {
		c = c.Query
	}
	texts = c.truncate(texts, inputType)
	started := clock.MonoNow()
	var tokens atomic.Int64
	ectx := ctx
	if recorder != nil {
		ectx = llm.WithRetriedAttempt(ctx, func(_ context.Context, err error, d time.Duration) {
			recorder.RecordEmbeddingCall(ctx, CallRecord{
				Provider: c.ProviderName(), Model: c.Model(), Scope: ScopePrefix + string(inputType),
				Texts: texts, InputCount: len(texts), Duration: d, Err: err,
			})
		})
	}
	vecs, err := c.encode(ectx, texts, inputType, &tokens)
	if recorder != nil {
		recorder.RecordEmbeddingCall(ctx, CallRecord{
			Provider: c.ProviderName(), Model: c.Model(), Scope: ScopePrefix + string(inputType),
			Texts: texts, InputCount: len(texts), InputTokens: int(tokens.Load()), Duration: clock.Since(started), Err: err,
		})
	}
	if err != nil {
		if _, ok := err.(*llm.RateLimitResetError); ok {
			return nil, err
		}
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil, err
		}
		if isTransient(err) {
			c.down.Store(true)
		}
		return nil, &BatchError{Err: err}
	}
	c.down.Store(false)
	if len(vecs) != len(texts) {
		return nil, &ValidationError{Msg: fmt.Sprintf("Embeddings backend returned %d vectors for %d input texts; expected exact 1:1 alignment", len(vecs), len(texts))}
	}
	for i, v := range vecs {
		if err := validate(v, i, c.dim); err != nil {
			return nil, err
		}
	}
	return vecs, nil
}

// Encode is encode_query or encode_documents: Embed without the token cap, the trace, the health note and the checks of
// the vectors.
func (c *Client) Encode(ctx context.Context, texts []string, inputType InputType) ([][]float64, error) {
	if c.dim == 0 {
		return nil, errors.New("Embeddings not initialized. Call initialize() first.") //nolint:staticcheck // ST1005: the text reaches callers
	}
	if inputType == Query && c.Query != nil {
		c = c.Query
	}
	return c.encode(ctx, texts, inputType, new(atomic.Int64))
}

// EnsureReachable fails fast while the health note is set and a ["ping"] probe still fails
// transiently; any other outcome clears the note.
func (c *Client) EnsureReachable(ctx context.Context) error {
	if !c.down.Load() {
		return nil
	}
	if _, err := c.Embed(ctx, []string{"ping"}, Document); err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return err
		}
		var quota *llm.RateLimitResetError
		if isTransient(err) || errors.As(err, &quota) {
			return &UnavailableError{Err: err}
		}
		c.down.Store(false)
	}
	return nil
}

func isTransient(err error) bool { return dimension.IsTransient(err) || tei.IsTransient(err) }

func (c *Client) prefix(t InputType) string {
	if t == Query {
		return c.QueryPrefix
	}
	return c.PassagePrefix
}

func (c *Client) truncate(texts []string, t InputType) []string {
	if c.MaxInputTokens == nil || len(texts) == 0 {
		return texts
	}
	budget := *c.MaxInputTokens
	if p := c.prefix(t); p != "" {
		budget -= c.Encoding.Count(p)
	}
	res := c.Encoding.TruncateMany(texts, max(budget, 0))
	out := make([]string, len(res))
	for i, r := range res {
		out[i] = r.Text
	}
	return out
}

func validate(v []float64, i, dim int) error {
	switch n := len(v); {
	case n == 0:
		return &ValidationError{Msg: fmt.Sprintf("embedding %d has dimension 0; expected %d", i, dim)}
	case n != dim:
		return &ValidationError{Msg: fmt.Sprintf("embedding %d has dimension %d; expected %d", i, n, dim)}
	}
	bad := 0
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			bad++
		}
	}
	if bad > 0 {
		return &ValidationError{Msg: fmt.Sprintf("embedding %d contains %d non-finite value(s) (NaN/Inf) of %d; the embedding backend produced an unusable vector", i, bad, len(v))}
	}
	return nil
}

func (c *Client) slotsChan() chan struct{} {
	c.slotsOnce.Do(func() { c.slots = make(chan struct{}, max(c.MaxConcurrent, 1)) })
	return c.slots
}

// encode renews the token of a subscription login that is about to expire, and once more when the API rejects it.
func (c *Client) encode(ctx context.Context, texts []string, t InputType, tokens *atomic.Int64) ([][]float64, error) {
	if c.Backend == nil || c.Backend.Login == nil {
		return c.encodeBatches(ctx, texts, t, tokens)
	}
	login := c.Backend.Login
	if err := login.EnsureFresh(ctx); err != nil {
		return nil, err
	}
	vecs, err := c.encodeBatches(ctx, texts, t, tokens)
	if se := (*dimension.StatusError)(nil); !errors.As(err, &se) || se.Code != 401 {
		return vecs, err
	}
	if err := login.Refresh(ctx, "reactive (401 from embeddings API)", true); err != nil {
		return nil, err
	}
	return c.encodeBatches(ctx, texts, t, tokens)
}

func (c *Client) encodeBatches(ctx context.Context, texts []string, t InputType, tokens *atomic.Int64) (vecs [][]float64, err error) {
	if len(texts) == 0 {
		return nil, nil
	}
	var budget *remote.Budget
	if c.Hosted != nil {
		budget = c.Hosted.retry.Budget()
		defer func() {
			if err == nil {
				err = c.Hosted.check(vecs)
			}
		}()
	}
	if prefix := c.prefix(t); prefix != "" {
		p := make([]string, len(texts))
		for i, t := range texts {
			p[i] = prefix + t
		}
		texts = p
	}
	size := c.BatchSize
	if size < 1 {
		size = len(texts)
	}
	var batches [][]string
	for i := 0; i < len(texts); i += size {
		batches = append(batches, texts[i:min(i+size, len(texts))])
	}
	slots := c.slotsChan()
	run := func(ctx context.Context, batch []string) ([][]float64, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		defer func() { <-slots }()
		return c.embedBatch(ctx, batch, t, budget, tokens)
	}
	var out [][]float64
	if min(max(c.MaxConcurrent, 1), len(batches)) == 1 {
		for _, b := range batches {
			v, err := run(ctx, b)
			if err != nil {
				return nil, err
			}
			out = append(out, v...)
		}
		return out, nil
	}
	type result struct {
		vecs [][]float64
		err  error
	}
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make([]chan result, len(batches))
	var wg sync.WaitGroup
	for i, b := range batches {
		results[i] = make(chan result, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := run(bctx, b)
			results[i] <- result{v, err}
		}()
	}
	for _, ch := range results {
		r := <-ch
		if r.err != nil {
			cancel()
			wg.Wait()
			return nil, r.err
		}
		out = append(out, r.vecs...)
	}
	return out, nil
}

// RequestBody is the body of one batch as it goes on the wire.
func (c *Client) RequestBody(ctx context.Context, input []string) ([]byte, error) {
	b := c.Backend
	m := pyjson.NewOrderedMap()
	m.Set("model", b.Model)
	in := make([]any, len(input))
	for i, s := range input {
		in[i] = s
	}
	m.Set("input", in)
	if c.SendBankAsUser && c.BankID != nil {
		if id := c.BankID(ctx); id != "" {
			m.Set("user", id)
		}
	}
	if b.Dimensions != nil {
		m.Set("dimensions", int64(*b.Dimensions))
	}
	m.Set("encoding_format", "base64")
	if b.ExtraBody != nil {
		for k, v := range b.ExtraBody.All() {
			m.Set(k, v)
		}
	}
	s, err := pyjson.Dumps(m, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}

func (c *Client) embedBatch(ctx context.Context, batch []string, t InputType, budget *remote.Budget, tokens *atomic.Int64) ([][]float64, error) {
	if c.Hosted != nil {
		return c.Hosted.Embed(ctx, batch, t, budget, tokens)
	}
	if c.TEI != nil {
		return c.TEI.Embed(ctx, batch)
	}
	if c.Local != nil {
		return c.Local.Embed(ctx, batch)
	}
	body, err := c.RequestBody(ctx, batch)
	if err != nil {
		return nil, err
	}
	resp, err := c.Backend.Post(ctx, body)
	if err != nil {
		var se *dimension.StatusError
		if errors.As(err, &se) && se.Code == 429 && se.ErrCode == "insufficient_quota" {
			now := c.Clock
			if now == nil {
				now = clock.Real{}
			}
			at := now.Now().UTC().Add(QuotaDeferSeconds * time.Second)
			return nil, &llm.RateLimitResetError{RetryAt: at, Msg: fmt.Sprintf("Embeddings quota exhausted (%s/%s); retry at %s: %s",
				c.Backend.ProviderName(), c.Backend.Model, pyfmt.Isoformat(at), err.Error())}
		}
		return nil, err
	}
	return parseResponse(resp, tokens)
}

func parseResponse(resp []byte, tokens *atomic.Int64) ([][]float64, error) {
	var out struct {
		Data []struct {
			Index     json.Number     `json:"index"`
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
		Usage *struct {
			PromptTokens *int64 `json:"prompt_tokens"`
			TotalTokens  *int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return nil, &dimension.ResponseError{Msg: "embeddings response: " + err.Error()}
	}
	if len(out.Data) == 0 {
		return nil, &dimension.ResponseError{Msg: "No embedding data received"}
	}
	type item struct {
		index int64
		vec   []float64
	}
	items := make([]item, len(out.Data))
	for i, d := range out.Data {
		idx, err := strconv.ParseInt(d.Index.String(), 10, 64)
		if err != nil {
			return nil, &dimension.ResponseError{Msg: "embeddings response: index " + d.Index.String()}
		}
		v, err := decodeVector(d.Embedding)
		if err != nil {
			return nil, err
		}
		items[i] = item{idx, v}
	}
	if u := out.Usage; u != nil {
		if u.PromptTokens != nil && *u.PromptTokens != 0 {
			tokens.Add(*u.PromptTokens)
		} else if u.TotalTokens != nil {
			tokens.Add(*u.TotalTokens)
		}
	}
	slices.SortStableFunc(items, func(a, b item) int {
		switch {
		case a.index < b.index:
			return -1
		case a.index > b.index:
			return 1
		}
		return 0
	})
	vecs := make([][]float64, len(items))
	for i, it := range items {
		vecs[i] = it.vec
	}
	return vecs, nil
}

func decodeVector(raw json.RawMessage) ([]float64, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, &dimension.ResponseError{Msg: "embeddings response: " + err.Error()}
		}
		if len(b)%4 != 0 {
			return nil, &dimension.ResponseError{Msg: "bytes length not a multiple of item size"}
		}
		v := make([]float64, len(b)/4)
		for i := range v {
			v[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:])))
		}
		return v, nil
	}
	var nums []json.Number
	if err := json.Unmarshal(raw, &nums); err != nil {
		return nil, &dimension.ResponseError{Msg: "embeddings response: " + err.Error()}
	}
	v := make([]float64, len(nums))
	for i, n := range nums {
		f, err := strconv.ParseFloat(n.String(), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return nil, &dimension.ResponseError{Msg: "embeddings response: " + err.Error()}
		}
		v[i] = f
	}
	return v, nil
}

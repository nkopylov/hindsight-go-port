package embeddings

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

const hostedTimeout = 60 * time.Second

// probeInput is the input type of the startup request that learns the dimension.
const probeInput InputType = ""

// HostedBackend is an embeddings API with a request format of its own: cohere, google, litellm,
// nvidia and zeroentropy.
type HostedBackend struct {
	Provider string
	Model    string
	// Dim is the length of the vectors; 0 asks the API at startup.
	Dim int

	timeout time.Duration
	http    *http.Client
	retry   remote.Retry
	json    pyjson.Options

	start   func(ctx context.Context) error // runs once before the first request; may be nil
	header  func() (http.Header, error)
	url     string
	body    func(texts []string, t InputType) any
	parse   func(answer []byte, tokens *atomic.Int64) ([][]float64, error)
	failure func(error) error // the text around a failed request; may be nil
	aligned string            // the error text of an answer with too few or too many vectors; "" leaves it to Embed

	// startFailure is failure for the startup request, noVector the error of its answer without a vector.
	startFailure func(error) error
	noVector     error
	// checkDim runs once, on the length of the first vector; may be nil.
	checkDim func(got int) error
	checked  atomic.Bool
}

func newHosted(provider, model string, retry remote.Retry) *HostedBackend {
	return &HostedBackend{Provider: provider, Model: model, timeout: hostedTimeout, retry: retry,
		http: &http.Client{Transport: remote.Transport(hostedTimeout)}, json: pyjson.Options{EnsureASCII: true}}
}

// Dimension signs in where the API needs it and returns the length of the vectors.
func (b *HostedBackend) Dimension(ctx context.Context) (int, error) {
	if b.start != nil {
		if err := b.start(ctx); err != nil {
			return 0, err
		}
	}
	if b.Dim == 0 {
		vecs, err := b.post(ctx, []string{"test"}, probeInput, b.retry.Budget(), new(atomic.Int64))
		if err != nil {
			if b.startFailure != nil {
				err = b.startFailure(err)
			}
			return 0, err
		}
		if len(vecs) == 0 {
			return 0, b.noVector
		}
		b.Dim = len(vecs[0])
	}
	slog.Info(fmt.Sprintf("Embeddings: %s provider initialized (model: %s, dim: %d)", b.Provider, b.Model, b.Dim))
	return b.Dim, nil
}

// Embed is one batch: one request and its retries.
func (b *HostedBackend) Embed(ctx context.Context, texts []string, t InputType, budget *remote.Budget, tokens *atomic.Int64) ([][]float64, error) {
	vecs, err := b.post(ctx, texts, t, budget, tokens)
	if err != nil && b.failure != nil && isHTTPError(err) {
		err = b.failure(err)
	}
	if err == nil && b.aligned != "" && len(vecs) != len(texts) {
		return nil, remote.Raise("RuntimeError", b.aligned, len(vecs), len(texts))
	}
	return vecs, err
}

func (b *HostedBackend) post(ctx context.Context, texts []string, t InputType, budget *remote.Budget, tokens *atomic.Int64) ([][]float64, error) {
	body, err := pyjson.Dumps(b.body(texts, t), b.json)
	if err != nil {
		return nil, err
	}
	answer, err := remote.Do(ctx, b.retry, budget, b.Provider, func() ([]byte, error) {
		h, err := b.header()
		if err != nil {
			return nil, err
		}
		return remote.Post(ctx, b.http, b.url, h, []byte(body), b.timeout)
	})
	if err != nil {
		return nil, err
	}
	return b.parse(answer, tokens)
}

func bearer(key string) func() (http.Header, error) {
	h := http.Header{}
	if key != "" {
		h.Set("Authorization", "Bearer "+key)
	}
	return func() (http.Header, error) { return h, nil }
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func anys(texts []string) []any {
	out := make([]any, len(texts))
	for i, t := range texts {
		out[i] = t
	}
	return out
}

// check looks once at the vectors of a whole call.
func (b *HostedBackend) check(vecs [][]float64) error {
	if b.checkDim == nil || len(vecs) == 0 || b.checked.Swap(true) {
		return nil
	}
	return b.checkDim(len(vecs[0]))
}

// decode reads a 2xx answer into out.
func decode(provider string, answer []byte, out any) error {
	if err := json.Unmarshal(answer, out); err != nil {
		return remote.Raise("ValidationError", "%s embeddings answer: %v", provider, err)
	}
	return nil
}

// vectors reads lists of numbers and base64 strings of float32.
func vectors(provider string, raws []json.RawMessage) ([][]float64, error) {
	out := make([][]float64, len(raws))
	for i, raw := range raws {
		if len(raw) == 0 || string(raw) == "null" {
			return nil, remote.Raise("ValidationError", "%s embeddings answer: item %d has no vector", provider, i)
		}
		var err error
		if out[i], err = decodeVector(raw); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// indexed is the OpenAI-shaped list of vectors.
type indexed struct {
	Data *[]indexedVector `json:"data"`
}

type indexedVector struct {
	Index     *int            `json:"index"`
	Embedding json.RawMessage `json:"embedding"`
}

// byIndex returns the vectors in the order of their indexes.
func (a indexed) byIndex(provider string) ([][]float64, error) {
	if a.Data == nil {
		return nil, remote.Raise("ValidationError", "%s embeddings answer: no data", provider)
	}
	data := *a.Data
	for i, d := range data {
		if d.Index == nil {
			return nil, remote.Raise("ValidationError", "%s embeddings answer: item %d has no index", provider, i)
		}
	}
	slices.SortStableFunc(data, func(x, y indexedVector) int { return cmp.Compare(*x.Index, *y.Index) })
	raws := make([]json.RawMessage, len(data))
	for i, d := range data {
		raws[i] = d.Embedding
	}
	return vectors(provider, raws)
}

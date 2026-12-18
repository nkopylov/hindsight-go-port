package embeddings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tei"
)

// teiTimeout is RemoteTEIEmbeddings' default; 1.3.0 has no setting for it.
const teiTimeout = 30 * time.Second

// TEIBackend is the tei provider (RemoteTEIEmbeddings): POST {base}/embed {"inputs": [...]}, the
// dimension probed at startup with ["test"].
type TEIBackend struct {
	*tei.Client
	// ModelID is what /info answered at startup; only the log shows it.
	ModelID string
}

// NewTEIBackend is the backend of a TEI server at baseURL.
func NewTEIBackend(baseURL string) *TEIBackend {
	return &TEIBackend{Client: tei.New(baseURL, teiTimeout)}
}

// RequestError is a failed /embed or startup request: "TEI embedding request failed: ..." or
// "Failed to connect to TEI server at ...: ...".
type RequestError struct {
	Msg string
	Err error
}

func (e *RequestError) Error() string   { return e.Msg }
func (e *RequestError) Unwrap() error   { return e.Err }
func (e *RequestError) PyClass() string { return "RuntimeError" }

// AnswerError is a 2xx answer the client cannot read, named like the Python exception it raises.
type AnswerError struct{ Class, Msg string }

func (e *AnswerError) Error() string   { return e.Msg }
func (e *AnswerError) PyClass() string { return e.Class }

// isHTTPError is _HTTP_ERRORS: an error answer or a transport failure, the errors the provider
// rewraps; anything else (an unreadable answer) passes through as it is.
func isHTTPError(err error) bool {
	return tei.IsTransient(err) || errors.As(err, new(interface{ StatusCode() int }))
}

// Dimension checks /info and returns the length of the vector of ["test"]; 0 when the server
// answers no vector.
func (b *TEIBackend) Dimension(ctx context.Context) (int, error) {
	slog.Info("Embeddings: initializing TEI provider at " + b.BaseURL)
	dim, err := b.probe(ctx)
	if err != nil {
		if isHTTPError(err) {
			return 0, &RequestError{Msg: fmt.Sprintf("Failed to connect to TEI server at %s: %s", b.BaseURL, err), Err: err}
		}
		return 0, err
	}
	d := "None"
	if dim > 0 {
		d = fmt.Sprint(dim)
	}
	slog.Info(fmt.Sprintf("Embeddings: TEI provider initialized (model: %s, dim: %s)", b.ModelID, d))
	return dim, nil
}

func (b *TEIBackend) probe(ctx context.Context) (int, error) {
	data, err := b.Do(ctx, http.MethodGet, "/info", nil, nil)
	if err != nil {
		return 0, err
	}
	info, err := loads(data)
	if err != nil {
		return 0, err
	}
	m, ok := info.(*pyjson.OrderedMap)
	if !ok {
		return 0, &AnswerError{Class: "AttributeError", Msg: fmt.Sprintf("'%s' object has no attribute 'get'", pyval.TypeName(info))}
	}
	b.ModelID = "unknown"
	if v, ok := m.Get("model_id"); ok {
		b.ModelID = fmt.Sprint(v)
	}
	vecs, err := b.embed(ctx, []string{"test"})
	if err != nil {
		return 0, err
	}
	if len(vecs) == 0 {
		return 0, nil
	}
	return len(vecs[0]), nil
}

// Embed is one batch: one request, its vectors in the server's order.
func (b *TEIBackend) Embed(ctx context.Context, batch []string) ([][]float64, error) {
	vecs, err := b.embed(ctx, batch)
	if err != nil && isHTTPError(err) {
		return nil, &RequestError{Msg: "TEI embedding request failed: " + err.Error(), Err: err}
	}
	return vecs, err
}

// EmbedBody is the /embed request body as it goes on the wire.
func EmbedBody(inputs []string) ([]byte, error) {
	in := make([]any, len(inputs))
	for i, s := range inputs {
		in[i] = s
	}
	m := pyjson.NewOrderedMap()
	m.Set("inputs", in)
	s, err := pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
	return []byte(s), err
}

func (b *TEIBackend) embed(ctx context.Context, inputs []string) ([][]float64, error) {
	body, err := EmbedBody(inputs)
	if err != nil {
		return nil, err
	}
	data, err := b.Do(ctx, http.MethodPost, "/embed", body, nil)
	if err != nil {
		return nil, err
	}
	v, err := loads(data)
	if err != nil {
		return nil, err
	}
	rows, ok := v.([]any)
	if !ok {
		return nil, &AnswerError{Class: "RuntimeError", Msg: fmt.Sprintf("TEI /embed answered a %s, not a list of vectors", pyval.TypeName(v))}
	}
	out := make([][]float64, len(rows))
	for i, r := range rows {
		nums, ok := r.([]any)
		if !ok {
			return nil, &AnswerError{Class: "RuntimeError", Msg: fmt.Sprintf("TEI /embed answered a %s as vector %d", pyval.TypeName(r), i)}
		}
		vec := make([]float64, len(nums))
		for j, n := range nums {
			switch x := n.(type) {
			case float64:
				vec[j] = x
			case int64:
				vec[j] = float64(x)
			case *big.Int:
				vec[j], _ = new(big.Float).SetInt(x).Float64()
			default:
				return nil, &AnswerError{Class: "RuntimeError", Msg: fmt.Sprintf("TEI /embed answered a %s in vector %d", pyval.TypeName(n), i)}
			}
		}
		out[i] = vec
	}
	return out, nil
}

func loads(data []byte) (any, error) {
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, &AnswerError{Class: "JSONDecodeError", Msg: err.Error()}
	}
	return v, nil
}

package embed

import (
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

const (
	connectTimeout = 10 * time.Second
	readTimeout    = 300 * time.Second
)

// remoteAPI is an HTTP embeddings API; transient errors are retried.
type remoteAPI struct {
	info
	url       string
	header    http.Header
	dims      int // asked for; 0 leaves the model's own size
	batchSize int
	http      *http.Client
	retry     remote.Retry
	slots     chan struct{} // the requests in flight of all callers; nil is no limit
	dimension atomic.Int64  // 0 until the first answer
}

func newRemote(s *config.StaticConfig, i info, url, key string) *remoteAPI {
	r := &remoteAPI{info: i, url: url, header: http.Header{}, dims: deref(s.KBEmbeddingsDimensions), batchSize: max(1, s.KBEmbeddingsBatchSize),
		http: newHTTP(), retry: remote.NewRetry(5, 0.5, 4, 60)}
	r.dimension.Store(int64(r.dims))
	if key != "" {
		r.header.Set("Authorization", "Bearer "+key)
	}
	if n := s.KBEmbeddingsMaxInFlight; n > 0 {
		r.slots = make(chan struct{}, n)
	}
	return r
}

func newHTTP() *http.Client {
	tr := remote.Transport(readTimeout)
	tr.DialContext = (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = connectTimeout
	return &http.Client{Transport: tr}
}

func (r *remoteAPI) dimensionOf(ctx context.Context, e kb.Embedder) (int, error) {
	if r.dimension.Load() == 0 {
		text := probe
		if _, err := e.EmbedQuery(ctx, kb.QueryInput{Text: &text}); err != nil {
			return 0, err
		}
	}
	return int(r.dimension.Load()), nil
}

func (r *remoteAPI) request(ctx context.Context, body *pyjson.OrderedMap) (any, error) {
	text, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return nil, err
	}
	return remote.Do(ctx, r.retry, r.retry.Budget(), "knowledge-"+r.provider, func() (any, error) {
		// A slot is held per attempt: a request that waits for its next one leaves it to others.
		if r.slots != nil {
			acquired := kb.Timed(ctx, "embed.wait_slot")
			select {
			case r.slots <- struct{}{}:
				acquired()
				defer func() { <-r.slots }()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		a, err := remote.PostAnswer(ctx, r.http, r.url, r.header, []byte(text), readTimeout)
		if err != nil {
			return nil, err
		}
		return answerJSON(a)
	})
}

var jsonType = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^application/(?:[\w.+-]+?\+)?json`) })

// answerJSON is aiohttp's response.json().
func answerJSON(a *remote.Answer) (any, error) {
	if t := strings.ToLower(a.Header.Get("Content-Type")); !jsonType().MatchString(t) {
		return nil, remote.Raise("ContentTypeError", "%d, message=%s, url=%s", a.Status,
			pyval.Repr("Attempt to decode JSON with unexpected mimetype: "+t), pyval.Repr(a.URL))
	}
	return remote.JSON(a.Body)
}

func (r *remoteAPI) vectors(raw any, expected int) ([][]float64, error) {
	items, err := pyval.Iter(raw)
	if err != nil {
		return nil, remote.Raise("TypeError", "object of type '%s' has no len()", pyval.TypeName(raw))
	}
	if len(items) != expected {
		return nil, remote.Raise("RuntimeError", "%s returned %d embeddings for %d inputs", r.provider, len(items), expected)
	}
	out := make([][]float64, len(items))
	for i, v := range items {
		list, err := pyval.Iter(v)
		if err != nil {
			return nil, remote.Raise("TypeError", "%v", err)
		}
		if out[i], err = normalize(list); err != nil {
			return nil, err
		}
	}
	if len(out) > 0 {
		r.dimension.CompareAndSwap(0, int64(len(out[0])))
	}
	return out, nil
}

// rows reads the vectors of an OpenAI-shaped answer in the order of their indexes.
func (r *remoteAPI) rows(answer any, expected int) ([][]float64, error) {
	data, err := item(answer, "data")
	if err != nil {
		return nil, err
	}
	rows, err := pyval.Iter(data)
	if err != nil {
		return nil, remote.Raise("TypeError", "%v", err)
	}
	type row struct{ at, index any }
	order := make([]row, len(rows))
	for i, v := range rows {
		order[i].at = v
		if order[i].index, err = item(v, "index"); err != nil {
			return nil, err
		}
	}
	var failed error
	slices.SortStableFunc(order, func(a, b row) int {
		c, err := compare(a.index, b.index)
		if err != nil && failed == nil {
			failed = err
		}
		return c
	})
	if failed != nil {
		return nil, failed
	}
	found := make([]any, len(order))
	for i, v := range order {
		if found[i], err = item(v.at, "embedding"); err != nil {
			return nil, err
		}
	}
	return r.vectors(found, expected)
}

func compare(a, b any) (int, error) {
	if x, ok := a.(string); ok {
		if y, ok := b.(string); ok {
			return strings.Compare(x, y), nil
		}
	}
	x, _, xok := number(a)
	y, _, yok := number(b)
	if !xok || !yok {
		return 0, remote.Raise("TypeError", "'<' not supported between instances of '%s' and '%s'", pyval.TypeName(a), pyval.TypeName(b))
	}
	switch {
	case x < y:
		return -1, nil
	case x > y:
		return 1, nil
	}
	return 0, nil
}

// item is v[key].
func item(v any, key string) (any, error) {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		if e, ok := x.Get(key); ok {
			return e, nil
		}
		return nil, remote.Raise("KeyError", "'%s'", key)
	case string:
		return nil, remote.Raise("TypeError", "string indices must be integers, not 'str'")
	case []any:
		return nil, remote.Raise("TypeError", "list indices must be integers or slices, not str")
	}
	return nil, remote.Raise("TypeError", "'%s' object is not subscriptable", pyval.TypeName(v))
}

func number(v any) (f float64, isInt, ok bool) {
	switch x := v.(type) {
	case float64:
		return x, false, true
	case int64:
		return float64(x), true, true
	case *big.Int:
		f, _ := new(big.Float).SetInt(x).Float64()
		return f, true, true
	case bool:
		if x {
			return 1, true, true
		}
		return 0, true, true
	}
	return 0, false, false
}

// normalize is l2_normalize. The sum of squares is CPython's sum(): compensated from the first float on, except where
// it adds an integer.
func normalize(raw []any) ([]float64, error) {
	out := make([]float64, len(raw))
	sum, c, floats := 0.0, 0.0, false
	for i, v := range raw {
		x, isInt, ok := number(v)
		if !ok {
			if _, dict := v.(*pyjson.OrderedMap); dict || v == nil {
				t := pyval.TypeName(v)
				return nil, remote.Raise("TypeError", "unsupported operand type(s) for *: '%s' and '%s'", t, t)
			}
			return nil, remote.Raise("TypeError", "can't multiply sequence by non-int of type '%s'", pyval.TypeName(v))
		}
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, remote.Raise("JSONDecodeError", "a vector holds a number that is not finite")
		}
		out[i] = x
		sq := float64(x * x) // the conversion keeps arm64 from fusing it into the sum
		if isInt || !floats {
			sum += sq
			floats = floats || !isInt
			continue
		}
		t := sum + sq
		if math.Abs(sum) >= math.Abs(sq) {
			c += (sum - t) + sq
		} else {
			c += (sq - t) + sum
		}
		sum = t
	}
	if c != 0 && !math.IsInf(c, 0) && !math.IsNaN(c) {
		sum += c
	}
	if n := math.Sqrt(sum); n != 0 {
		for i := range out {
			out[i] /= n
		}
	}
	return out, nil
}

func dataURL(data []byte, mime string) string {
	return fmt.Sprintf("data:%s;base64,%s", mime, base64.StdEncoding.EncodeToString(data))
}

func textPart(text string) *pyjson.OrderedMap { return object("type", "text", "text", text) }

// urlPart is an OpenAI-style part, such as {"type": "image_url", "image_url": {"url": ...}}.
func urlPart(kind string, data []byte, mime string) *pyjson.OrderedMap {
	return object("type", kind, kind, object("url", dataURL(data, mime)))
}

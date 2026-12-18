package rerank

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/rerank/cohere"
	"github.com/nkopylov/hindsight-go-port/internal/tei"
)

// teiSlots is RemoteTEICrossEncoder._global_semaphore: one request cap for every TEI reranker of
// the process, replaced when a reranker is built with another TEI_MAX_CONCURRENT.
var teiSlots struct {
	sync.Mutex
	ch  chan struct{}
	max int
}

func setTEISlots(n int) {
	teiSlots.Lock()
	defer teiSlots.Unlock()
	if teiSlots.ch == nil || teiSlots.max != n {
		teiSlots.max, teiSlots.ch = n, make(chan struct{}, max(n, 1))
	}
}

func currentTEISlots() chan struct{} {
	teiSlots.Lock()
	defer teiSlots.Unlock()
	return teiSlots.ch
}

// TEI is the tei provider (RemoteTEICrossEncoder): one POST {base}/rerank per query and batch of
// texts, all in flight at once under the process-wide cap, scores as the server returns them.
type TEI struct {
	client        *tei.Client
	batchSize     int
	maxConcurrent int
	// bankID is the value of cohere.BankHeader; nil sends none.
	bankID func(context.Context) string

	mu      sync.Mutex
	modelID *string
}

func newTEI(url string, timeout float64, batchSize, maxConcurrent int) *TEI {
	c := tei.New(url, time.Duration(timeout*float64(time.Second)))
	c.StrictOSErrors = true
	setTEISlots(maxConcurrent)
	return &TEI{client: c, batchSize: batchSize, maxConcurrent: maxConcurrent}
}

func (*TEI) ProviderName() string { return "tei" }

// TEIError is a failed request: "TEI rerank request failed: ..." or "Failed to connect to TEI
// server at ...: ...".
type TEIError struct {
	Msg string
	Err error
}

func (e *TEIError) Error() string   { return e.Msg }
func (e *TEIError) Unwrap() error   { return e.Err }
func (e *TEIError) PyClass() string { return "RuntimeError" }

func isTEIHTTPError(err error) bool {
	var se *cohere.StatusError
	return errors.As(err, &se) || tei.IsTransient(err)
}

// Initialize asks /info for the model id once; until it succeeds the reranker is not ready.
func (t *TEI) Initialize(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.modelID != nil {
		return nil
	}
	slog.Info(fmt.Sprintf("Reranker: initializing TEI provider at %s (batch_size=%d, max_concurrent=%d)", t.client.BaseURL, t.batchSize, t.maxConcurrent))
	data, err := t.client.Do(ctx, http.MethodGet, "/info", nil, nil)
	if err != nil {
		if isTEIHTTPError(err) {
			return &TEIError{Msg: fmt.Sprintf("Failed to connect to TEI server at %s: %s", t.client.BaseURL, err), Err: err}
		}
		return err
	}
	info, err := loadsResponse(data)
	if err != nil {
		return err
	}
	m, ok := info.(*pyjson.OrderedMap)
	if !ok {
		return teiRaise("AttributeError", "'%s' object has no attribute 'get'", pyval.TypeName(info))
	}
	id := "unknown"
	if v, ok := m.Get("model_id"); ok {
		id = fmt.Sprint(v)
	}
	t.modelID = &id
	slog.Info(fmt.Sprintf("Reranker: TEI provider initialized (model: %s)", id))
	return nil
}

type teiTask struct {
	query   string
	indices []int
	texts   []string
}

// Predict initializes on first use, then scores every pair; a pair the server leaves out scores 0.0.
func (t *TEI) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
	if err := t.Initialize(ctx); err != nil {
		return nil, err
	}
	if len(pairs) == 0 {
		return []float64{}, nil
	}
	if t.batchSize == 0 {
		return nil, teiRaise("ValueError", "range() arg 3 must not be zero")
	}
	var queries []string
	groups := map[string][]int{}
	for i, p := range pairs {
		if _, ok := groups[p[0]]; !ok {
			queries = append(queries, p[0])
		}
		groups[p[0]] = append(groups[p[0]], i)
	}
	var tasks []teiTask
	for _, q := range queries {
		idx := groups[q]
		for i := 0; t.batchSize > 0 && i < len(idx); i += t.batchSize {
			b := idx[i:min(i+t.batchSize, len(idx))]
			texts := make([]string, len(b))
			for j, at := range b {
				texts[j] = pairs[at][1]
			}
			tasks = append(tasks, teiTask{q, b, texts})
		}
	}
	results := make([][]teiScore, len(tasks))
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	failed := func() bool { mu.Lock(); defer mu.Unlock(); return first != nil }
	slots := currentTEISlots()
	for i, task := range tasks {
		if failed() {
			break
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return nil, ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			r, err := t.rerank(ctx, task)
			mu.Lock()
			defer mu.Unlock()
			if err != nil && first == nil {
				first = err
			}
			results[i] = r
		}()
	}
	wg.Wait()
	if first != nil {
		return nil, first
	}
	scores := make([]float64, len(pairs))
	for i, task := range tasks {
		for _, r := range results[i] {
			at := r.index
			if at < 0 {
				at += int64(len(task.indices))
			}
			if at < 0 || at >= int64(len(task.indices)) {
				return nil, teiRaise("IndexError", "list index out of range")
			}
			scores[task.indices[at]] = r.score
		}
	}
	return scores, nil
}

type teiScore struct {
	index int64
	score float64
}

// TEIRerankBody is the /rerank request body as it goes on the wire.
func TEIRerankBody(query string, texts []string) ([]byte, error) {
	in := make([]any, len(texts))
	for i, s := range texts {
		in[i] = s
	}
	m := pyjson.NewOrderedMap()
	m.Set("query", query)
	m.Set("texts", in)
	m.Set("return_text", false)
	s, err := pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
	return []byte(s), err
}

func (t *TEI) rerank(ctx context.Context, task teiTask) ([]teiScore, error) {
	body, err := TEIRerankBody(task.query, task.texts)
	if err != nil {
		return nil, err
	}
	var h http.Header
	if t.bankID != nil {
		if id := t.bankID(ctx); id != "" {
			h = http.Header{cohere.BankHeader: {id}}
		}
	}
	data, err := t.client.Do(ctx, http.MethodPost, "/rerank", body, h)
	if err != nil {
		if isTEIHTTPError(err) {
			return nil, &TEIError{Msg: "TEI rerank request failed: " + err.Error(), Err: err}
		}
		return nil, err
	}
	v, err := loadsResponse(data)
	if err != nil {
		return nil, err
	}
	return parseTEIScores(v)
}

// loadsResponse is aiohttp's response.json(): a blank body is None.
func loadsResponse(data []byte) (any, error) {
	for _, b := range data {
		if b != ' ' && b != '\t' && b != '\n' && b != '\r' {
			v, err := pyjson.Loads(data)
			if err != nil {
				return nil, teiRaise("JSONDecodeError", "%v", err)
			}
			return v, nil
		}
	}
	return nil, nil
}

// parseTEIScores is [(r["index"], r["score"]) for r in results].
func parseTEIScores(v any) ([]teiScore, error) {
	var results []any
	switch x := v.(type) {
	case []any:
		results = x
	case *pyjson.OrderedMap:
		for k := range x.All() {
			results = append(results, k)
		}
	case string:
		for _, r := range x {
			results = append(results, string(r))
		}
	default:
		return nil, teiRaise("TypeError", "'%s' object is not iterable", pyval.TypeName(v))
	}
	out := make([]teiScore, len(results))
	for i, r := range results {
		item, ok := r.(*pyjson.OrderedMap)
		if !ok {
			switch r.(type) {
			case string:
				return nil, teiRaise("TypeError", "string indices must be integers, not 'str'")
			case []any:
				return nil, teiRaise("TypeError", "list indices must be integers or slices, not str")
			}
			return nil, teiRaise("TypeError", "'%s' object is not subscriptable", pyval.TypeName(r))
		}
		for _, key := range []string{"index", "score"} {
			if _, ok := item.Get(key); !ok {
				return nil, teiRaise("KeyError", "'%s'", key)
			}
		}
		rawIndex, _ := item.Get("index")
		rawScore, _ := item.Get("score")
		idx, ok := rawIndex.(int64)
		if !ok {
			return nil, teiRaise("TypeError", "list indices must be integers or slices, not %s", pyval.TypeName(rawIndex))
		}
		switch s := rawScore.(type) {
		case float64:
			out[i] = teiScore{idx, s}
		case int64:
			out[i] = teiScore{idx, float64(s)}
		default:
			return nil, teiRaise("TypeError", "float() argument must be a string or a real number, not '%s'", pyval.TypeName(s))
		}
	}
	return out, nil
}

func teiRaise(class, format string, args ...any) error {
	return &cohere.AnswerError{Class: class, Msg: fmt.Sprintf(format, args...)}
}

// Package cohere calls Cohere-compatible /rerank endpoints: {model, query, documents[, top_n]} in,
// {results: [{index, relevance_score}, ...]} out. Cohere, SiliconFlow, ZeroEntropy and OpenRouter
// speak it; Body, Scores and Header adapt it to APIs that take one query and its documents in another
// shape.
package cohere

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/azureauth"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

// BankHeader names the bank a request is made for, when the server opts in.
const BankHeader = "X-Hindsight-Bank-Id"

// Client is one endpoint.
type Client struct {
	APIKey string
	Model  string
	URL    string
	// SendTopN adds top_n, the number of documents, to the body.
	SendTopN bool
	// BankID is the value of BankHeader; nil or "" sends none.
	BankID func(context.Context) string
	// ExtraBody is merged last into every request body.
	ExtraBody *pyjson.OrderedMap
	// Body replaces the Cohere request, Scores the reading of the Cohere answer.
	Body   func(query string, docs []string) *pyjson.OrderedMap
	Scores func(answer any, scores []float64) error
	// Header replaces the Authorization header made of APIKey.
	Header func() (http.Header, error)
	// MaxDocs splits the documents of a query over several requests; 0 sends them in one.
	MaxDocs int
	// Parallel sends the requests of a call at once, no more than its size over all calls; nil sends
	// one after another.
	Parallel chan struct{}

	timeout time.Duration
	http    *http.Client
}

// New is a client whose timeout bounds the connect and each wait for data, not the whole request.
func New(apiKey, model, url string, timeout time.Duration, sendTopN bool) *Client {
	return &Client{APIKey: apiKey, Model: model, URL: url, SendTopN: sendTopN, timeout: timeout, http: &http.Client{Transport: remote.Transport(timeout)}}
}

// Predict scores (query, document) pairs, one request or more per distinct query.
func (c *Client) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
	var queries []string
	groups := map[string][]int{}
	for i, p := range pairs {
		if _, ok := groups[p[0]]; !ok {
			queries = append(queries, p[0])
		}
		groups[p[0]] = append(groups[p[0]], i)
	}
	type request struct {
		query string
		at    []int
	}
	var requests []request
	for _, q := range queries {
		for part := range slices.Chunk(groups[q], cmp.Or(c.MaxDocs, len(pairs))) {
			requests = append(requests, request{q, part})
		}
	}
	out := make([]float64, len(pairs))
	send := func(ctx context.Context, r request) error {
		docs := make([]string, len(r.at))
		for i, at := range r.at {
			docs[i] = pairs[at][1]
		}
		scores, err := c.scores(ctx, r.query, docs)
		for i, s := range scores {
			out[r.at[i]] = s
		}
		return err
	}
	if c.Parallel == nil {
		for _, r := range requests {
			if err := send(ctx, r); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make([]chan error, len(requests))
	for i := range errs {
		errs[i] = make(chan error, 1)
	}
	go func() {
		for i, r := range requests {
			select {
			case c.Parallel <- struct{}{}:
				go func() {
					defer func() { <-c.Parallel }()
					errs[i] <- send(pctx, r)
				}()
			case <-pctx.Done():
				errs[i] <- pctx.Err()
			}
		}
	}()
	var first error
	for _, ch := range errs {
		if err := <-ch; err != nil && first == nil {
			first = err
			cancel()
		}
	}
	if first != nil {
		return nil, first
	}
	return out, nil
}

func (c *Client) body(query string, docs []string) ([]byte, error) {
	if c.Body != nil {
		s, err := pyjson.Dumps(c.Body(query, docs), pyjson.Options{EnsureASCII: true})
		return []byte(s), err
	}
	return c.cohereBody(query, Texts(docs))
}

func (c *Client) cohereBody(query any, docs []any) ([]byte, error) {
	m := pyjson.NewOrderedMap()
	m.Set("model", c.Model)
	m.Set("query", query)
	m.Set("documents", docs)
	m.Set("return_documents", false)
	if c.SendTopN {
		m.Set("top_n", int64(len(docs)))
	}
	if c.ExtraBody != nil {
		for k, v := range c.ExtraBody.All() {
			m.Set(k, v)
		}
	}
	s, err := pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
	return []byte(s), err
}

// scores is one request: a score per document, 0.0 for one the endpoint left out.
func (c *Client) scores(ctx context.Context, query string, docs []string) ([]float64, error) {
	body, err := c.body(query, docs)
	if err != nil {
		return nil, err
	}
	return c.post(ctx, body, len(docs))
}

// Rerank is one Cohere request whose query and documents are texts or objects, for endpoints that read pictures.
func (c *Client) Rerank(ctx context.Context, query any, docs []any) ([]float64, error) {
	body, err := c.cohereBody(query, docs)
	if err != nil {
		return nil, err
	}
	return c.post(ctx, body, len(docs))
}

func (c *Client) post(ctx context.Context, body []byte, docs int) ([]float64, error) {
	key, err := azureauth.Key(ctx, c.APIKey)
	if err != nil {
		return nil, err
	}
	header := http.Header{"Authorization": {"Bearer " + key}}
	if c.Header != nil {
		if header, err = c.Header(); err != nil {
			return nil, err
		}
	}
	if c.BankID != nil {
		if id := c.BankID(ctx); id != "" {
			header.Set(BankHeader, id)
		}
	}
	data, err := remote.Post(ctx, c.http, c.URL, header, body, c.timeout)
	if err != nil {
		return nil, err
	}
	v, err := remote.JSON(data)
	if err != nil {
		return nil, err
	}
	scores := make([]float64, docs)
	if c.Scores != nil {
		return scores, c.Scores(v, scores)
	}
	return scores, Fill(scores, v, "results", "index", "relevance_score")
}

// Texts is docs as a JSON list.
func Texts(docs []string) []any {
	out := make([]any, len(docs))
	for i, d := range docs {
		out[i] = d
	}
	return out
}

// Fill reads the list at key of answer, one object per document: its place under index, its score
// under scoreKey. An index may count from the end, and a document the answer does not name keeps
// its 0.0.
func Fill(scores []float64, answer any, key, index, scoreKey string) error {
	obj, ok := answer.(*pyjson.OrderedMap)
	if !ok {
		return remote.Raise("AttributeError", "'%s' object has no attribute 'get'", pyval.TypeName(answer))
	}
	raw, ok := obj.Get(key)
	if !ok {
		return nil
	}
	var results []any
	switch x := raw.(type) {
	case []any:
		results = x
	case *pyjson.OrderedMap:
		for k := range x.All() {
			results = append(results, k)
		}
	default:
		return remote.Raise("TypeError", "'%s' object is not iterable", pyval.TypeName(raw))
	}
	for _, r := range results {
		item, _ := r.(*pyjson.OrderedMap)
		switch r.(type) {
		case *pyjson.OrderedMap:
		case string:
			return remote.Raise("TypeError", "string indices must be integers, not 'str'")
		case []any:
			return remote.Raise("TypeError", "list indices must be integers or slices, not str")
		default:
			return remote.Raise("TypeError", "'%s' object is not subscriptable", pyval.TypeName(r))
		}
		for _, k := range []string{scoreKey, index} {
			if _, ok := item.Get(k); !ok {
				return remote.Raise("KeyError", "'%s'", k)
			}
		}
		rawScore, _ := item.Get(scoreKey)
		rawIndex, _ := item.Get(index)
		i, ok := rawIndex.(int64)
		if !ok {
			return remote.Raise("TypeError", "list indices must be integers or slices, not %s", pyval.TypeName(rawIndex))
		}
		if i < 0 {
			i += int64(len(scores))
		}
		if i < 0 || i >= int64(len(scores)) {
			return remote.Raise("IndexError", "list assignment index out of range")
		}
		switch s := rawScore.(type) {
		case float64:
			scores[i] = s
		case int64:
			scores[i] = float64(s)
		default:
			return remote.Raise("TypeError", "float() argument must be a string or a real number, not '%s'", pyval.TypeName(s))
		}
	}
	return nil
}

// SetTransport replaces the connection to the endpoint.
func (c *Client) SetTransport(t http.RoundTripper) { c.http.Transport = t }

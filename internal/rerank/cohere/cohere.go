// Package cohere calls Cohere-compatible /rerank endpoints: {model, query, documents[, top_n]} in,
// {results: [{index, relevance_score}, ...]} out. Cohere, SiliconFlow, ZeroEntropy and OpenRouter
// speak it.
package cohere

import (
	"context"
	"net/http"
	"time"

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

	timeout time.Duration
	http    *http.Client
}

// New is a client whose timeout bounds the connect and each wait for data, not the whole request.
func New(apiKey, model, url string, timeout time.Duration, sendTopN bool) *Client {
	return &Client{APIKey: apiKey, Model: model, URL: url, SendTopN: sendTopN, timeout: timeout, http: &http.Client{Transport: remote.Transport(timeout)}}
}

// Predict scores (query, document) pairs, one request per distinct query.
func (c *Client) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
	var queries []string
	groups := map[string][]int{}
	for i, p := range pairs {
		if _, ok := groups[p[0]]; !ok {
			queries = append(queries, p[0])
		}
		groups[p[0]] = append(groups[p[0]], i)
	}
	out := make([]float64, len(pairs))
	for _, q := range queries {
		docs := make([]string, len(groups[q]))
		for i, at := range groups[q] {
			docs[i] = pairs[at][1]
		}
		scores, err := c.scores(ctx, q, docs)
		if err != nil {
			return nil, err
		}
		for i, at := range groups[q] {
			out[at] = scores[i]
		}
	}
	return out, nil
}

func (c *Client) body(query string, docs []string) ([]byte, error) {
	m := pyjson.NewOrderedMap()
	m.Set("model", c.Model)
	m.Set("query", query)
	documents := make([]any, len(docs))
	for i, d := range docs {
		documents[i] = d
	}
	m.Set("documents", documents)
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
	header := http.Header{"Authorization": {"Bearer " + c.APIKey}}
	if c.BankID != nil {
		if id := c.BankID(ctx); id != "" {
			header.Set(BankHeader, id)
		}
	}
	data, err := remote.Post(ctx, c.http, c.URL, header, body, c.timeout)
	if err != nil {
		return nil, err
	}
	return parse(data, len(docs))
}

// parse reads the scores of n documents; an index may count from the end, and one the answer does
// not name scores 0.0.
func parse(data []byte, n int) ([]float64, error) {
	v, err := remote.JSON(data)
	if err != nil {
		return nil, err
	}
	obj, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, remote.Raise("AttributeError", "'%s' object has no attribute 'get'", pyval.TypeName(v))
	}
	scores := make([]float64, n)
	raw, ok := obj.Get("results")
	if !ok {
		return scores, nil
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
		return nil, remote.Raise("TypeError", "'%s' object is not iterable", pyval.TypeName(raw))
	}
	for _, r := range results {
		item, _ := r.(*pyjson.OrderedMap)
		switch r.(type) {
		case *pyjson.OrderedMap:
		case string:
			return nil, remote.Raise("TypeError", "string indices must be integers, not 'str'")
		case []any:
			return nil, remote.Raise("TypeError", "list indices must be integers or slices, not str")
		default:
			return nil, remote.Raise("TypeError", "'%s' object is not subscriptable", pyval.TypeName(r))
		}
		for _, key := range []string{"relevance_score", "index"} {
			if _, ok := item.Get(key); !ok {
				return nil, remote.Raise("KeyError", "'%s'", key)
			}
		}
		rawScore, _ := item.Get("relevance_score")
		rawIndex, _ := item.Get("index")
		i, ok := rawIndex.(int64)
		if !ok {
			return nil, remote.Raise("TypeError", "list indices must be integers or slices, not %s", pyval.TypeName(rawIndex))
		}
		if i < 0 {
			i += int64(n)
		}
		if i < 0 || i >= int64(n) {
			return nil, remote.Raise("IndexError", "list assignment index out of range")
		}
		switch s := rawScore.(type) {
		case float64:
			scores[i] = s
		case int64:
			scores[i] = float64(s)
		default:
			return nil, remote.Raise("TypeError", "float() argument must be a string or a real number, not '%s'", pyval.TypeName(s))
		}
	}
	return scores, nil
}

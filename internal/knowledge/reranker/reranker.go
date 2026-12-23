// Package reranker is the reranker of knowledge banks (HINDSIGHT_API_KB_RERANKER_*): one Cohere-compatible endpoint
// that may read pictures.
package reranker

import (
	"context"
	"encoding/base64"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/rerank/cohere"
)

const timeout = 60 * time.Second

// UnavailableError is a request that failed for good (503).
type UnavailableError struct{ Err error }

func (e *UnavailableError) Error() string {
	return "knowledge reranker unavailable: " + e.Err.Error()
}

// Item is a query or a document: a text, or a JPEG with an optional text.
type Item struct {
	Text string
	JPEG []byte
}

type Reranker struct {
	client *cohere.Client
	retry  remote.Retry
}

// New is nil when no reranker is configured.
func New(s *config.StaticConfig) *Reranker {
	if s.KBRerankerURL == nil || s.KBRerankerModel == nil {
		return nil
	}
	key := ""
	if s.KBRerankerAPIKey != nil {
		key = *s.KBRerankerAPIKey
	}
	c := cohere.New(key, *s.KBRerankerModel, *s.KBRerankerURL, timeout, true)
	if s.RerankerSendBankAsHeader {
		c.BankID = func(ctx context.Context) string {
			if tc := llm.TraceContextFrom(ctx); tc != nil && tc.BankID != nil {
				return *tc.BankID
			}
			return ""
		}
	}
	return &Reranker{client: c, retry: remote.NewRetry(s.RerankerMaxRetries, s.RerankerInitialBackoff, s.RerankerMaxBackoff, s.RerankerRetryBudget)}
}

// Scores is one request: the relevance of each document, 0.0 for one the endpoint left out.
func (r *Reranker) Scores(ctx context.Context, query Item, docs []Item) ([]float64, error) {
	q := any(query.Text)
	if query.JPEG != nil {
		m := picture(query.JPEG)
		if query.Text != "" {
			m.Set("text", query.Text)
		}
		q = m
	}
	documents := make([]any, len(docs))
	for i, d := range docs {
		documents[i] = d.Text
		if d.JPEG != nil {
			m := picture(d.JPEG)
			m.Set("text", d.Text)
			documents[i] = m
		}
	}
	scores, err := remote.Do(ctx, r.retry, r.retry.Budget(), "kb_reranker", func() ([]float64, error) {
		return r.client.Rerank(ctx, q, documents)
	})
	switch err.(type) {
	case nil:
		return scores, nil
	case *remote.StatusError, *remote.TransportError:
		return nil, &UnavailableError{Err: err}
	}
	return nil, err
}

func picture(jpeg []byte) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("type", "image")
	m.Set("b64", base64.StdEncoding.EncodeToString(jpeg))
	return m
}

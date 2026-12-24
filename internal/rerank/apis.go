package rerank

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/googleauth"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/rerank/cohere"
)

const (
	hindsightURL     = "https://inference.hindsight.ai/v1/rerank"
	hindsightModel   = "hs-rerank-1"
	hindsightTimeout = time.Minute
	googleURL        = "https://discoveryengine.googleapis.com/v1/projects/"
	googleMaxDocs    = 200
)

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func nvidiaClient(c config.RerankMember, key string) *cohere.Client {
	cl := cohere.New(key, c.NvidiaModel, strings.TrimRight(c.NvidiaBaseURL, "/")+"/retrieval/"+strings.Trim(c.NvidiaModel, "/")+"/reranking",
		seconds(c.NvidiaTimeout), false)
	cl.MaxDocs, cl.Parallel = c.NvidiaBatchSize, make(chan struct{}, c.NvidiaMaxConcurrent)
	cl.Body = func(query string, docs []string) *pyjson.OrderedMap {
		passages := make([]any, len(docs))
		for i, d := range docs {
			passages[i] = object("text", d)
		}
		return object("model", cl.Model, "query", object("text", query), "passages", passages)
	}
	cl.Scores = func(answer any, scores []float64) error {
		if m, ok := answer.(*pyjson.OrderedMap); ok {
			if _, ok := m.Get("rankings"); !ok {
				return remote.Raise("ValidationError", "nvidia rerank answer: no rankings")
			}
		}
		return cohere.Fill(scores, answer, "rankings", "index", "logit")
	}
	return cl
}

// alibabaClient speaks the format of the configured URL: DashScope's own API nests what its
// Cohere-compatible one takes flat.
func alibabaClient(c config.RerankMember, key string) *cohere.Client {
	cl := cohere.New(key, c.AlibabaModel, c.AlibabaBaseURL, seconds(c.AlibabaTimeout), false)
	native := strings.Contains(c.AlibabaBaseURL, "/services/rerank/")
	cl.Body = func(query string, docs []string) *pyjson.OrderedMap {
		n := int64(len(docs))
		m := object("model", cl.Model, "query", query, "documents", cohere.Texts(docs), "top_n", n, "return_documents", false)
		options := m
		if native {
			options = object("top_n", n)
			m = object("model", cl.Model, "input", object("query", query, "documents", cohere.Texts(docs)), "parameters", options)
		}
		if instruct := deref(c.AlibabaInstruct); instruct != "" {
			options.Set("instruct", instruct)
		}
		return m
	}
	cl.Scores = func(answer any, scores []float64) error {
		if m, ok := answer.(*pyjson.OrderedMap); ok && native {
			answer, _ = m.Get("output")
		}
		return cohere.Fill(scores, answer, "results", "index", "relevance_score")
	}
	return cl
}

func litellmClient(c config.RerankMember) *cohere.Client {
	cl := cohere.New("", c.LitellmModel, strings.TrimRight(c.LitellmAPIBase, "/")+"/rerank", seconds(c.LitellmTimeout), false)
	cl.Header = func() (http.Header, error) {
		h := http.Header{}
		if key := deref(c.LitellmAPIKey); key != "" {
			h.Set("Authorization", "Bearer "+key)
		}
		return h, nil
	}
	cl.Body = func(query string, docs []string) *pyjson.OrderedMap {
		return object("model", cl.Model, "query", query, "documents", cohere.Texts(docs), "top_n", int64(len(docs)))
	}
	cl.Scores = func(answer any, scores []float64) error {
		for _, item := range items(answer, "results") {
			if _, ok := item.Get("relevance_score"); !ok {
				score, ok := item.Get("score")
				if !ok {
					score = 0.0
				}
				item.Set("relevance_score", score)
			}
		}
		return cohere.Fill(scores, answer, "results", "index", "relevance_score")
	}
	return cl
}

// items are the objects of the list at key.
func items(answer any, key string) (out []*pyjson.OrderedMap) {
	m, _ := answer.(*pyjson.OrderedMap)
	if m == nil {
		return nil
	}
	list, _ := m.Get(key)
	l, _ := list.([]any)
	for _, v := range l {
		if o, ok := v.(*pyjson.OrderedMap); ok {
			out = append(out, o)
		}
	}
	return out
}

// google is the ranking API of Discovery Engine; Initialize signs in.
type google struct {
	*hostedModel
	keyFile string

	mu    sync.Mutex
	creds *googleauth.Credentials
}

func newGoogle(c config.RerankMember) *google {
	cl := cohere.New("", c.GoogleModel, googleURL+deref(c.GoogleProjectID)+"/locations/global/rankingConfigs/default_ranking_config:rank",
		seconds(c.GoogleTimeout), false)
	g := &google{hostedModel: &hostedModel{name: "google", client: cl}, keyFile: deref(c.GoogleServiceAccountKey)}
	cl.MaxDocs = googleMaxDocs
	cl.Header = func() (http.Header, error) {
		g.mu.Lock()
		creds := g.creds
		g.mu.Unlock()
		if creds == nil {
			return nil, errors.New("Reranker not initialized. Call initialize() first.") //nolint:staticcheck // ST1005: the text reaches callers
		}
		return creds.Header()
	}
	cl.Body = func(query string, docs []string) *pyjson.OrderedMap {
		records := make([]any, len(docs))
		for i, d := range docs {
			records[i] = object("id", strconv.Itoa(i), "content", d)
		}
		return object("model", cl.Model, "query", query, "records", records, "topN", int64(len(docs)))
	}
	cl.Scores = func(answer any, scores []float64) error {
		for _, item := range items(answer, "records") {
			if id, _ := item.Get("id"); id != nil {
				if s, ok := id.(string); ok {
					n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
					if err != nil {
						return remote.Raise("ValueError", "invalid literal for int() with base 10: '%s'", s)
					}
					item.Set("id", n)
				}
			}
		}
		return cohere.Fill(scores, answer, "records", "id", "score")
	}
	return g
}

func (g *google) Initialize(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.creds != nil {
		return nil
	}
	creds, err := googleauth.Load(ctx, g.keyFile)
	g.creds = creds
	return err
}

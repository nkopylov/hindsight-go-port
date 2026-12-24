// Package rerank is recall's cross-encoder stage: a scoring model over (query, document) pairs
// and the ordering of the merged candidates by its scores.
package rerank

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/cloudkey"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/localmodel"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/rerank/cohere"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// Model scores (query, document) pairs.
type Model interface {
	ProviderName() string
	Predict(ctx context.Context, pairs [][2]string) ([]float64, error)
}

// RRF is the passthrough model: every pair scores 0.5, so the RRF order stands.
type RRF struct{}

func (RRF) ProviderName() string { return "rrf" }

func (RRF) Predict(_ context.Context, pairs [][2]string) ([]float64, error) {
	out := make([]float64, len(pairs))
	for i := range out {
		out[i] = 0.5
	}
	return out, nil
}

// unloaded stands for a configured provider that was not loaded because reranking was off at
// startup; a bank that turns reranking on gets this error from recall.
type unloaded struct{ name string }

func (u unloaded) ProviderName() string { return u.name }

func (u unloaded) Predict(context.Context, [][2]string) ([]float64, error) {
	return nil, fmt.Errorf("reranker provider '%s' was not loaded: reranking was disabled at startup", u.name)
}

const (
	cohereURL            = "https://api.cohere.com/v1/rerank"
	zeroentropyURL       = "https://api.zeroentropy.dev"
	defaultMaxConcurrent = 16
)

// Providers are the reranker providers an unknown name's error lists.
var Providers = []string{"local", "tei", "cohere", "zeroentropy", "siliconflow", "nvidia", "typesafe", "hindsight",
	"alibaba", "google", "flashrank", "onnx", "litellm", "litellm-sdk", "rrf", "jina-mlx"}

// FromConfig builds the configured reranker, a Failover when fallback members are configured. A
// provider the port does not call is accepted unloaded while reranking is disabled globally and is a
// startup error otherwise.
func FromConfig(s *config.StaticConfig, enableReranking bool) (*CrossEncoder, error) {
	chain := s.RerankerChain()
	members := make([]Model, len(chain))
	for i, c := range chain {
		m, err := newMember(s, c, enableReranking)
		if err != nil {
			return nil, err
		}
		members[i] = m
	}
	if len(members) == 1 {
		return &CrossEncoder{Model: members[0]}, nil
	}
	return &CrossEncoder{Model: &Failover{Members: members, now: clock.MonoNow, until: make([]time.Time, len(members))}}, nil
}

func bankFromTrace(ctx context.Context) string {
	if tc := llm.TraceContextFrom(ctx); tc != nil && tc.BankID != nil {
		return *tc.BankID
	}
	return ""
}

func deref(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

func newMember(s *config.StaticConfig, c config.RerankMember, enableReranking bool) (*Member, error) {
	p := strings.ToLower(c.Provider)
	m := &Member{MaxTokensPerCandidate: c.MaxTokensPerCandidate}
	if m.MaxTokensPerCandidate != nil {
		enc, err := tokenizer.Get(s.TokenizerEncoding)
		if err != nil {
			return nil, err
		}
		m.Encoding = enc
	}
	var (
		key    *string
		keyEnv string
		slots  int
		client func(key string) *cohere.Client
		name   = p
	)
	switch p {
	case "rrf":
		m.Model = RRF{}
		return m, nil
	case "local":
		if !enableReranking {
			m.Model = unloaded{p}
			return m, nil
		}
		l := &local{modelName: cmp.Or(c.LocalModel, localmodel.DefaultCrossEncoder), envName: c.EnvName,
			timeout: seconds(c.LocalTimeout), slots: make(chan struct{}, max(c.LocalMaxConcurrent, 1))}
		m.Model, m.traced, m.modelName = l, true, l.modelName
		return m, nil
	case "tei":
		if deref(c.TeiURL) == "" {
			return nil, fmt.Errorf("%s is required when %s is 'tei'", c.EnvName("TEI_URL"), c.EnvName("PROVIDER"))
		}
		t := newTEI(*c.TeiURL, c.TeiHTTPTimeout, c.TeiBatchSize, c.TeiMaxConcurrent)
		if s.RerankerSendBankAsHeader {
			t.bankID = bankFromTrace
		}
		m.Model, m.traced = t, true
		return m, nil
	case "cohere":
		url := deref(c.CohereBaseURL)
		if url == "" {
			url = cohereURL
		}
		key, keyEnv, slots = c.CohereAPIKey, c.EnvName("COHERE_API_KEY"), cmp.Or(c.CohereMaxConcurrent, defaultMaxConcurrent)
		client = func(k string) *cohere.Client {
			return cohere.New(k, c.CohereModel, url, seconds(c.CohereTimeout), false)
		}
	case "openrouter":
		name = "cohere"
		key, keyEnv, slots = c.OpenrouterAPIKey, c.EnvName("OPENROUTER_API_KEY"), defaultMaxConcurrent
		if c.Index == 0 {
			keyEnv += ", HINDSIGHT_API_OPENROUTER_API_KEY, or HINDSIGHT_API_LLM_API_KEY"
		}
		client = func(k string) *cohere.Client {
			cl := cohere.New(k, c.OpenrouterModel, c.OpenrouterBaseURL, seconds(c.OpenrouterTimeout), false)
			if extra, err := pyjson.Loads(c.OpenrouterExtraBody); err == nil {
				if m, ok := extra.(*pyjson.OrderedMap); ok && m.Len() > 0 {
					cl.ExtraBody = m
				}
			}
			return cl
		}
	case "zeroentropy":
		base := deref(c.ZeroentropyBaseURL)
		if base == "" {
			base = zeroentropyURL
		}
		key, keyEnv = c.ZeroentropyAPIKey, c.EnvName("ZEROENTROPY_API_KEY")
		client = func(k string) *cohere.Client {
			return cohere.New(k, c.ZeroentropyModel, strings.TrimRight(base, "/")+"/v1/models/rerank", seconds(c.ZeroentropyTimeout), true)
		}
	case "siliconflow":
		key, keyEnv = c.SiliconflowAPIKey, c.EnvName("SILICONFLOW_API_KEY")
		client = func(k string) *cohere.Client {
			return cohere.New(k, c.SiliconflowModel, strings.TrimRight(c.SiliconflowBaseURL, "/")+"/rerank", seconds(c.SiliconflowTimeout), true)
		}
	case "nvidia":
		key, keyEnv = c.NvidiaAPIKey, c.EnvName("NVIDIA_API_KEY")
		client = func(k string) *cohere.Client { return nvidiaClient(c, k) }
	case "alibaba":
		key, keyEnv = c.AlibabaAPIKey, c.EnvName("ALIBABA_API_KEY")
		client = func(k string) *cohere.Client { return alibabaClient(c, k) }
	case "typesafe":
		l, err := newListwise(s, c)
		if err != nil {
			return nil, err
		}
		m.Model, m.modelName, m.retry = l, l.client.Name, rerankRetry(s)
		return m, nil
	case "litellm":
		return hostedMember(s, m, &hostedModel{name: p, client: litellmClient(c)}), nil
	case "hindsight":
		k := cloudkey.OrSaved(c.HindsightAPIKey)
		if k == "" {
			return nil, fmt.Errorf("%s is required when %s is 'hindsight' (or run `hindsight-admin cloud login`)", c.EnvName("HINDSIGHT_API_KEY"), c.EnvName("PROVIDER"))
		}
		return hostedMember(s, m, &hostedModel{name: "cohere", client: cohere.New(k, hindsightModel, hindsightURL, hindsightTimeout, false),
			slots: make(chan struct{}, defaultMaxConcurrent)}), nil
	case "google":
		if deref(c.GoogleProjectID) == "" {
			shared := ""
			if c.Index == 0 {
				shared = " (or HINDSIGHT_API_LLM_VERTEXAI_PROJECT_ID)"
			}
			return nil, fmt.Errorf("%s%s is required when %s is 'google'", c.EnvName("GOOGLE_PROJECT_ID"), shared, c.EnvName("PROVIDER"))
		}
		g := newGoogle(c)
		m = hostedMember(s, m, g.hostedModel)
		g.client.BankID = nil
		m.Model = g
		return m, nil
	default:
		if !slices.Contains(Providers, p) {
			quoted := make([]string, len(Providers))
			for i, n := range Providers {
				quoted[i] = "'" + n + "'"
			}
			return nil, errors.New("Unknown reranker provider: " + p + ". Supported: " + strings.Join(quoted, ", "))
		}
		if enableReranking {
			return nil, fmt.Errorf("reranker provider '%s' is not available in this build; set %s to local, rrf, tei, siliconflow, cohere, "+
				"openrouter, zeroentropy, nvidia, hindsight, alibaba, google, typesafe or litellm, or HINDSIGHT_API_ENABLE_RERANKING=false", p, c.EnvName("PROVIDER"))
		}
		m.Model = unloaded{p}
		return m, nil
	}
	if deref(key) == "" {
		return nil, fmt.Errorf("%s is required when %s is '%s'", keyEnv, c.EnvName("PROVIDER"), p)
	}
	r := &hostedModel{name: name, client: client(*key)}
	if slots != 0 {
		r.slots = make(chan struct{}, max(slots, 1))
	}
	return hostedMember(s, m, r), nil
}

func hostedMember(s *config.StaticConfig, m *Member, r *hostedModel) *Member {
	if s.RerankerSendBankAsHeader {
		r.client.BankID = bankFromTrace
	}
	m.Model, m.traced, m.modelName = r, true, r.client.Model
	m.retry = rerankRetry(s)
	return m
}

func rerankRetry(s *config.StaticConfig) *remote.Retry {
	return new(remote.NewRetry(s.RerankerMaxRetries, s.RerankerInitialBackoff, s.RerankerMaxBackoff, s.RerankerRetryBudget))
}

package embeddings

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/googleauth"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const (
	cohereBaseURL      = "https://api.cohere.com"
	cohereBatchSize    = 96
	GeminiBaseURL      = "https://generativelanguage.googleapis.com"
	litellmBatchSize   = 100
	zeroentropyBaseURL = "https://api.zeroentropy.dev"
	// geminiIPv4Timeout goes with HINDSIGHT_API_EMBEDDINGS_GEMINI_FORCE_IPV4.
	geminiIPv4Timeout = 10 * time.Second
)

var cohereDimensions = map[string]int{
	"embed-english-v3.0":            1024,
	"embed-multilingual-v3.0":       1024,
	"embed-english-light-v3.0":      384,
	"embed-multilingual-light-v3.0": 384,
	"embed-english-v2.0":            4096,
	"embed-multilingual-v2.0":       768,
}

var zeroentropyDimensions = []int{2560, 1280, 640, 320, 160, 80, 40}

func deref(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// hostedFromConfig builds the client of a provider with a request format of its own; nil when
// provider is none of them.
func hostedFromConfig(s *config.StaticConfig, provider string, environ []string) (*Client, error) {
	retry := remote.NewRetry(s.EmbeddingsMaxRetries, s.EmbeddingsInitialBackoff, s.EmbeddingsMaxBackoff, s.EmbeddingsRetryBudget)
	c := &Client{MaxConcurrent: s.EmbeddingsMaxConcurrentRequests, MaxInputTokens: s.EmbeddingsMaxInputTokens, Clock: clock.Real{}}
	var err error
	switch provider {
	case "cohere":
		c.BatchSize = cohereBatchSize
		c.Hosted, err = cohereBackend(s, retry, environ)
	case "google":
		c.Hosted, c.BatchSize, err = googleBackend(s, retry, environ)
	case "litellm":
		c.BatchSize, c.QueryPrefix, c.PassagePrefix = litellmBatchSize, s.EmbeddingsQueryPrefix, s.EmbeddingsPassagePrefix
		c.Hosted = litellmBackend(s, retry)
	case "nvidia":
		c.BatchSize = s.EmbeddingsNvidiaBatchSize
		c.Hosted, err = nvidiaBackend(s, retry)
	case "zeroentropy":
		c.BatchSize = s.EmbeddingsZeroentropyBatchSize
		c.Hosted, err = zeroentropyBackend(s, retry)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if c.Encoding, err = tokenizer.Get(s.TokenizerEncoding); err != nil {
		return nil, err
	}
	return c, nil
}

func required(names, provider string) error {
	return &config.Error{Msg: fmt.Sprintf("%s is required when HINDSIGHT_API_EMBEDDINGS_PROVIDER is '%s'", names, provider)}
}

func environValue(environ []string, name string) string {
	v := ""
	for _, kv := range environ {
		if x, ok := strings.CutPrefix(kv, name+"="); ok {
			v = x
		}
	}
	return v
}

func cohereBackend(s *config.StaticConfig, retry remote.Retry, environ []string) (*HostedBackend, error) {
	key := deref(s.EmbeddingsCohereAPIKey)
	if key == "" {
		return nil, required("HINDSIGHT_API_EMBEDDINGS_COHERE_API_KEY", "cohere")
	}
	b := newHosted("cohere", s.EmbeddingsCohereModel, retry)
	b.json = pyjson.Options{Separators: &[2]string{",", ":"}}
	b.header = bearer(key)
	base := strings.TrimRight(cmp.Or(deref(s.EmbeddingsCohereBaseURL), environValue(environ, "CO_API_URL"), cohereBaseURL), "/")
	size := s.EmbeddingsCohereOutputDimensions
	b.url, b.Dim = base+"/v1/embed", cohereDimensions[b.Model]
	if size != nil {
		b.url, b.Dim = base+"/v2/embed", *size
	}
	b.body = func(texts []string, t InputType) any {
		inputType := "search_document"
		if t == Query {
			inputType = "search_query"
		}
		m := object("texts", anys(texts), "model", b.Model, "input_type", inputType)
		if size != nil {
			m.Set("output_dimension", int64(*size))
			m.Set("embedding_types", []any{"float"})
		}
		return m
	}
	b.parse = func(answer []byte, tokens *atomic.Int64) ([][]float64, error) {
		var a struct {
			Embeddings json.RawMessage `json:"embeddings"`
			Meta       struct {
				BilledUnits struct {
					InputTokens float64 `json:"input_tokens"`
				} `json:"billed_units"`
			} `json:"meta"`
		}
		if err := decode(b.Provider, answer, &a); err != nil {
			return nil, err
		}
		var list []json.RawMessage
		var err error
		if size == nil {
			err = decode(b.Provider, a.Embeddings, &list)
		} else {
			var byType struct {
				Float *[]json.RawMessage `json:"float"`
			}
			if err = decode(b.Provider, a.Embeddings, &byType); err == nil && byType.Float == nil {
				err = remote.Raise("ValidationError", "cohere embeddings answer: no float vectors")
			} else if err == nil {
				list = *byType.Float
			}
		}
		if err != nil {
			return nil, err
		}
		tokens.Add(int64(a.Meta.BilledUnits.InputTokens))
		return vectors(b.Provider, list)
	}
	return b, nil
}

func zeroentropyBackend(s *config.StaticConfig, retry remote.Retry) (*HostedBackend, error) {
	key := deref(s.EmbeddingsZeroentropyAPIKey)
	if key == "" {
		return nil, required("HINDSIGHT_API_EMBEDDINGS_ZEROENTROPY_API_KEY or ZEROENTROPY_API_KEY", "zeroentropy")
	}
	if !slices.Contains(zeroentropyDimensions, s.EmbeddingsZeroentropyDimensions) {
		valid := make([]string, len(zeroentropyDimensions))
		for i, d := range zeroentropyDimensions {
			valid[i] = strconv.Itoa(d)
		}
		return nil, &config.Error{Msg: fmt.Sprintf("HINDSIGHT_API_EMBEDDINGS_ZEROENTROPY_DIMENSIONS must be one of %s, got %d",
			strings.Join(valid, ", "), s.EmbeddingsZeroentropyDimensions)}
	}
	b := newHosted("zeroentropy", s.EmbeddingsZeroentropyModel, retry)
	b.Dim, b.header = s.EmbeddingsZeroentropyDimensions, bearer(key)
	b.url = cmp.Or(strings.TrimRight(s.EmbeddingsZeroentropyBaseURL, "/"), zeroentropyBaseURL) + "/v1/models/embed"
	b.body = func(texts []string, t InputType) any {
		m := object("model", b.Model, "input", anys(texts), "input_type", string(t), "dimensions", int64(b.Dim),
			"encoding_format", s.EmbeddingsZeroentropyEncodingFormat)
		if s.EmbeddingsZeroentropyLatency != nil {
			m.Set("latency", *s.EmbeddingsZeroentropyLatency)
		}
		return m
	}
	b.failure = requestFailed("ZeroEntropy embedding request failed: ")
	b.parse = func(answer []byte, _ *atomic.Int64) ([][]float64, error) {
		var a struct {
			Results *[]struct {
				Embedding json.RawMessage `json:"embedding"`
			} `json:"results"`
		}
		if err := decode(b.Provider, answer, &a); err != nil {
			return nil, err
		}
		if a.Results == nil {
			return nil, remote.Raise("ValidationError", "zeroentropy embeddings answer: no results")
		}
		raws := make([]json.RawMessage, len(*a.Results))
		for i, r := range *a.Results {
			raws[i] = r.Embedding
		}
		return vectors(b.Provider, raws)
	}
	b.aligned = "ZeroEntropy returned %d embeddings for %d input texts; expected exact 1:1 alignment"
	return b, nil
}

func nvidiaBackend(s *config.StaticConfig, retry remote.Retry) (*HostedBackend, error) {
	key := deref(s.EmbeddingsNvidiaAPIKey)
	if key == "" {
		return nil, required("HINDSIGHT_API_EMBEDDINGS_NVIDIA_API_KEY", "nvidia")
	}
	b := newHosted("nvidia", s.EmbeddingsNvidiaModel, retry)
	b.Dim, b.header = s.EmbeddingsNvidiaDimensions, bearer(key)
	b.url = strings.TrimRight(s.EmbeddingsNvidiaBaseURL, "/") + "/embeddings"
	b.body = func(texts []string, t InputType) any {
		inputType := "passage"
		if t == Query {
			inputType = "query"
		}
		return object("model", b.Model, "input", anys(texts), "input_type", inputType, "dimensions", int64(b.Dim),
			"encoding_format", "float", "truncate", "END")
	}
	b.failure = requestFailed("NVIDIA embedding request failed: ")
	b.parse = b.parseIndexed
	b.aligned = "NVIDIA returned %d embeddings for %d input texts; expected exact 1:1 alignment"
	return b, nil
}

// litellmBackend is a LiteLLM proxy. A declared dimension is not sent, only checked on the first answer.
func litellmBackend(s *config.StaticConfig, retry remote.Retry) *HostedBackend {
	base := strings.TrimRight(s.EmbeddingsLitellmAPIBase, "/")
	b := newHosted("litellm", s.EmbeddingsLitellmModel, retry)
	b.header, b.url, b.parse = bearer(deref(s.EmbeddingsLitellmAPIKey)), base+"/embeddings", b.parseIndexed
	b.body = func(texts []string, _ InputType) any { return object("model", b.Model, "input", anys(texts)) }
	b.startFailure = requestFailed(fmt.Sprintf("Failed to connect to LiteLLM proxy at %s: ", base))
	b.noVector = remote.Raise("RuntimeError", "LiteLLM proxy at %s returned no embedding data for model %s; cannot detect the vector "+
		"dimension. Set HINDSIGHT_API_EMBEDDINGS_LITELLM_DIMENSIONS to declare it explicitly.", base, b.Model)
	if d := s.EmbeddingsLitellmDimensions; d != nil {
		b.Dim = *d
		b.checkDim = func(got int) error {
			if got == *d {
				return nil
			}
			return remote.Raise("RuntimeError", "HINDSIGHT_API_EMBEDDINGS_LITELLM_DIMENSIONS declares %d dimensions but model %s on the LiteLLM "+
				"proxy at %s returned %d. Correct the value, or unset it to let startup detect the dimension.", *d, b.Model, base, got)
		}
	}
	return b
}

func (b *HostedBackend) parseIndexed(answer []byte, _ *atomic.Int64) ([][]float64, error) {
	var a indexed
	if err := decode(b.Provider, answer, &a); err != nil {
		return nil, err
	}
	return a.byIndex(b.Provider)
}

func requestFailed(text string) func(error) error {
	return func(err error) error { return &RequestError{Msg: text + err.Error(), Err: err} }
}

// googleBackend is the Gemini API with a key, or Vertex AI with a project and Google sign-in.
func googleBackend(s *config.StaticConfig, retry remote.Retry, environ []string) (*HostedBackend, int, error) {
	project, model := deref(s.EmbeddingsVertexaiProjectID), s.EmbeddingsGeminiModel
	key := deref(s.EmbeddingsGeminiAPIKey)
	if project == "" && key == "" {
		return nil, 0, &config.Error{Msg: "HINDSIGHT_API_EMBEDDINGS_GEMINI_API_KEY or HINDSIGHT_API_LLM_API_KEY is required when " +
			"HINDSIGHT_API_EMBEDDINGS_PROVIDER is 'google' (set VERTEXAI_PROJECT_ID for Vertex AI auth instead)"}
	}
	if model == "" || strings.ContainsAny(model, "?&") || strings.Contains(model, "..") {
		return nil, 0, &config.Error{Msg: fmt.Sprintf("HINDSIGHT_API_EMBEDDINGS_GEMINI_MODEL=%q is not a model name", model)}
	}
	if project != "" {
		model = strings.TrimPrefix(model, "google/")
	}
	b := newHosted("google", model, retry)
	size := int64(*s.EmbeddingsGeminiOutputDimensionality)
	batch := s.EmbeddingsGeminiBatchSize
	b.aligned = "Gemini embeddings backend returned %d vectors for %d input texts (model " + strings.ReplaceAll(model, "%", "%%") + "); expected exact 1:1 alignment"
	content := func(text string, t InputType) *pyjson.OrderedMap {
		m := object("parts", []any{object("text", text)})
		if t == probeInput {
			m.Set("role", "user")
		}
		return m
	}
	if project == "" {
		path := model
		if !strings.HasPrefix(model, "models/") && !strings.HasPrefix(model, "tunedModels/") {
			path = "models/" + model
		}
		base := cmp.Or(environValue(environ, "GOOGLE_GEMINI_BASE_URL"), GeminiBaseURL)
		b.url = strings.TrimRight(base, "/") + "/v1beta/" + path + ":batchEmbedContents"
		h := http.Header{"X-Goog-Api-Key": {key}}
		if s.EmbeddingsGeminiForceIpv4 {
			b.timeout = geminiIPv4Timeout
			tr := remote.Transport(b.timeout)
			dial := tr.DialContext
			tr.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) { return dial(ctx, "tcp4", addr) }
			b.http = &http.Client{Transport: tr}
			h.Set("X-Server-Timeout", strconv.Itoa(int(b.timeout.Seconds())))
		}
		b.header = func() (http.Header, error) { return h, nil }
		b.body = func(texts []string, t InputType) any {
			requests := make([]any, len(texts))
			for i, text := range texts {
				requests[i] = object("content", content(text, t), "outputDimensionality", size, "model", path)
			}
			return object("requests", requests)
		}
	} else {
		one := strings.Contains(model, "gemini") && model != "gemini-embedding-001" || strings.Contains(model, "maas")
		b.url = VertexURL(project, cmp.Or(deref(s.EmbeddingsVertexaiRegion), "us-central1"), model, environValue(environ, "GOOGLE_VERTEX_BASE_URL"))
		if one {
			b.url, batch = b.url+":embedContent", 1
		} else {
			b.url += ":predict"
		}
		signIn(b, deref(s.EmbeddingsVertexaiServiceAccountKey))
		b.body = func(texts []string, t InputType) any {
			options := object("outputDimensionality", size)
			if one {
				return object("content", content(texts[0], t), "embedContentConfig", options)
			}
			instances := make([]any, len(texts))
			for i, text := range texts {
				instances[i] = object("content", text)
			}
			return object("instances", instances, "parameters", options)
		}
	}
	b.parse = func(answer []byte, _ *atomic.Int64) ([][]float64, error) {
		type vector struct {
			Values json.RawMessage `json:"values"`
		}
		var a struct {
			Embeddings  []vector `json:"embeddings"`
			Embedding   *vector  `json:"embedding"`
			Predictions []struct {
				Embeddings vector `json:"embeddings"`
			} `json:"predictions"`
		}
		if err := decode(b.Provider, answer, &a); err != nil {
			return nil, err
		}
		found := a.Embeddings
		if a.Embedding != nil {
			found = append(found, *a.Embedding)
		}
		for _, p := range a.Predictions {
			found = append(found, p.Embeddings)
		}
		raws := make([]json.RawMessage, len(found))
		for i, v := range found {
			raws[i] = v.Values
		}
		vecs, err := vectors(b.Provider, raws)
		for _, v := range vecs {
			normalize(v)
		}
		return vecs, err
	}
	return b, batch, nil
}

// VertexURL is the model's address on Vertex AI without the method; base replaces the region's own when set.
func VertexURL(project, region, model, base string) string {
	switch {
	case base != "":
	case region == "global":
		base = "https://aiplatform.googleapis.com"
	case region == "us" || region == "eu":
		base = "https://aiplatform." + region + ".rep.googleapis.com"
	default:
		base = "https://" + region + "-aiplatform.googleapis.com"
	}
	path := model
	if publisher, name, ok := strings.Cut(model, "/"); !ok {
		path = "publishers/google/models/" + model
	} else if publisher != "projects" && publisher != "models" && publisher != "publishers" {
		path = "publishers/" + publisher + "/models/" + name
	}
	if !strings.HasPrefix(path, "projects/") {
		path = "projects/" + project + "/locations/" + region + "/" + path
	}
	return strings.TrimRight(base, "/") + "/v1beta1/" + path
}

func signIn(b *HostedBackend, keyFile string) {
	var creds *googleauth.Credentials
	b.start = func(ctx context.Context) (err error) {
		creds, err = googleauth.Load(ctx, keyFile)
		return err
	}
	b.header = func() (http.Header, error) {
		if creds == nil {
			return nil, errors.New("google embeddings: not signed in")
		}
		h, err := creds.Header()
		if err == nil && creds.QuotaProject != "" {
			h.Set("X-Goog-User-Project", creds.QuotaProject)
		}
		return h, err
	}
}

func normalize(v []float64) {
	sum := 0.0
	for _, x := range v {
		sum += x * x
	}
	if n := math.Sqrt(sum); n != 0 {
		for i := range v {
			v[i] /= n
		}
	}
}

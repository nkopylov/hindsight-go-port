package embed

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/googleauth"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

const geminiDimension = 3072

// gemini is Gemini Embedding 2 on the Gemini API or on Vertex AI, one content per vector. Like Google's client it does
// not retry an answered request.
type gemini struct {
	info
	url       string // without the method
	path      string // the model as the Gemini API names it; "" on Vertex AI
	dims      int
	batchSize int
	http      *http.Client
	retryWait func(ctx context.Context) error

	key     string
	keyFile string
	mu      sync.Mutex
	creds   *googleauth.Credentials
}

func newGemini(s *config.StaticConfig, environ []string, i info) (*gemini, error) {
	g := &gemini{info: i, dims: deref(s.KBEmbeddingsDimensions), batchSize: max(1, s.KBEmbeddingsBatchSize), http: newHTTP(), retryWait: reconnectWait}
	if i.provider == "vertex" {
		project := deref(s.EmbeddingsVertexaiProjectID)
		if project == "" {
			return nil, valueError("HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=vertex needs HINDSIGHT_API_EMBEDDINGS_VERTEXAI_PROJECT_ID " +
				"(or HINDSIGHT_API_LLM_VERTEXAI_PROJECT_ID)")
		}
		g.keyFile = deref(s.EmbeddingsVertexaiServiceAccountKey)
		g.url = embeddings.VertexURL(project, cmp.Or(deref(s.EmbeddingsVertexaiRegion), "us-central1"), i.model, lookup(environ, "GOOGLE_VERTEX_BASE_URL"))
		return g, nil
	}
	g.key = strings.TrimSpace(cmp.Or(deref(s.KBEmbeddingsAPIKey), deref(s.EmbeddingsGeminiAPIKey), lookup(environ, "GOOGLE_API_KEY"), lookup(environ, "GEMINI_API_KEY")))
	if g.key == "" {
		return nil, valueError("No API key was provided. Please pass a valid API key. Learn how to create an API key at " +
			"https://aistudio.google.com/docs/api-key.")
	}
	g.path = i.model
	if !strings.HasPrefix(g.path, "models/") && !strings.HasPrefix(g.path, "tunedModels/") {
		g.path = "models/" + g.path
	}
	g.url = strings.TrimRight(cmp.Or(lookup(environ, "GOOGLE_GEMINI_BASE_URL"), embeddings.GeminiBaseURL), "/") + "/v1beta/" + g.path
	return g, nil
}

func (g *gemini) Dimension(context.Context) (int, error) { return cmp.Or(g.dims, geminiDimension), nil }

func (g *gemini) header(ctx context.Context) (http.Header, error) {
	if g.path != "" {
		return http.Header{"X-Goog-Api-Key": {g.key}}, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.creds == nil {
		c, err := googleauth.Load(ctx, g.keyFile)
		if err != nil {
			return nil, err
		}
		g.creds = c
	}
	h, err := g.creds.Header()
	if err == nil && g.creds.QuotaProject != "" {
		h.Set("X-Goog-User-Project", g.creds.QuotaProject)
	}
	return h, err
}

func (g *gemini) request(contents []any) (method string, body *pyjson.OrderedMap) {
	options := object()
	if g.dims != 0 {
		options.Set("outputDimensionality", int64(g.dims))
	}
	switch {
	case g.path != "":
		requests := make([]any, len(contents))
		for i, c := range contents {
			r := object("content", c)
			for k, v := range options.All() {
				r.Set(k, v)
			}
			r.Set("model", g.path)
			requests[i] = r
		}
		return ":batchEmbedContents", object("requests", requests)
	case g.predicts():
		instances := []any{}
		for _, c := range contents {
			if text := contentText(c); text != "" {
				instances = append(instances, object("content", text))
			}
		}
		body = object("instances", instances)
		if g.dims != 0 {
			body.Set("parameters", options)
		}
		return ":predict", body
	}
	body = object("content", contents[0])
	if g.dims != 0 {
		body.Set("embedContentConfig", options)
	}
	return ":embedContent", body
}

// predicts reports a Vertex AI model of the older request format, for texts only.
func (g *gemini) predicts() bool {
	return g.model == "gemini-embedding-001" || !strings.Contains(g.model, "gemini") && !strings.Contains(g.model, "maas")
}

func contentText(content any) string {
	parts, _ := content.(*pyjson.OrderedMap).Get("parts")
	for _, p := range parts.([]any) {
		if text, ok := p.(*pyjson.OrderedMap).Get("text"); ok {
			return text.(string)
		}
	}
	return ""
}

func (g *gemini) embed(ctx context.Context, contents []any) ([][]float64, error) {
	size, limit := g.batchSize, 1
	if g.path == "" && !g.predicts() {
		size, limit = 1, textConcurrency // embedContent takes one content
	}
	chunks := slices.Collect(slices.Chunk(contents, size))
	found := make([][][]float64, len(chunks))
	eg, ctx := errgroup.WithContext(ctx)
	eg.SetLimit(limit)
	for i, chunk := range chunks {
		eg.Go(func() error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			method, body := g.request(chunk)
			answer, err := g.post(ctx, method, body)
			if err == nil {
				found[i], err = geminiVectors(method, answer)
			}
			return err
		})
	}
	if err := eg.Wait(); err != nil {
		return nil, err
	}
	out := slices.Concat(found...)
	if len(out) != len(contents) {
		return nil, remote.Raise("RuntimeError", "Gemini returned %d embeddings for %d inputs", len(out), len(contents))
	}
	return out, nil
}

func (g *gemini) post(ctx context.Context, method string, body *pyjson.OrderedMap) (any, error) {
	text, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return nil, err
	}
	h, err := g.header(ctx)
	if err != nil {
		return nil, err
	}
	data, err := remote.Post(ctx, g.http, g.url+method, h, []byte(text), readTimeout)
	if disconnected(err) {
		if err := g.retryWait(ctx); err != nil {
			return nil, err
		}
		data, err = remote.Post(ctx, g.http, g.url+method, h, []byte(text), readTimeout)
	}
	if se, ok := err.(*remote.StatusError); ok {
		return nil, newGoogleError(se)
	}
	if err != nil {
		return nil, err
	}
	return remote.JSON(data)
}

// disconnected are the failures Google's client sends the request once more for.
func disconnected(err error) bool {
	te, ok := err.(*remote.TransportError)
	return ok && slices.Contains([]string{"ClientConnectorError", "ClientOSError", "ServerDisconnectedError"}, te.Class)
}

func reconnectWait(ctx context.Context) error {
	select {
	case <-time.After(time.Duration(1+rand.IntN(10)) * time.Second):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// googleError is google.genai's APIError.
type googleError struct {
	code int
	msg  string
}

func (e *googleError) Error() string   { return e.msg }
func (e *googleError) StatusCode() int { return e.code }
func (e *googleError) PyClass() string {
	if e.code >= 500 {
		return "ServerError"
	}
	return "ClientError"
}

func newGoogleError(se *remote.StatusError) error {
	details, err := pyjson.Loads([]byte(se.Body))
	if err != nil {
		details = object("message", se.Body, "status", http.StatusText(se.Code))
	}
	if l, ok := details.([]any); ok && len(l) == 1 {
		details = l[0]
	}
	var status any
	if m, ok := details.(*pyjson.OrderedMap); ok {
		if status, ok = m.Get("status"); !ok {
			if e, _ := m.Get("error"); e != nil {
				if e, ok := e.(*pyjson.OrderedMap); ok {
					status, _ = e.Get("status")
				}
			}
		}
	}
	str := func(v any) string {
		if s, ok := v.(string); ok {
			return s
		}
		return pyval.Repr(v)
	}
	return &googleError{code: se.Code, msg: fmt.Sprintf("%d %s. %s", se.Code, str(status), str(details))}
}

// geminiVectors reads the vectors where the method puts them; an answer without any has none.
func geminiVectors(method string, answer any) ([][]float64, error) {
	get := func(v any, key string) any {
		if m, ok := v.(*pyjson.OrderedMap); ok {
			v, _ := m.Get(key)
			return v
		}
		return nil
	}
	if _, _, ok := number(answer); ok {
		return nil, malformed()
	}
	var found any
	switch method {
	case ":batchEmbedContents":
		found = get(answer, "embeddings")
	case ":embedContent":
		if one := get(answer, "embedding"); pyval.Truthy(one) {
			found = []any{one}
		}
	default:
		each := []any{}
		predictions, _ := get(answer, "predictions").([]any)
		for _, p := range predictions {
			each = append(each, get(p, "embeddings"))
		}
		found = each
	}
	if !pyval.Truthy(found) {
		return nil, nil
	}
	list, ok := found.([]any)
	if !ok {
		return nil, malformed()
	}
	out := make([][]float64, len(list))
	for i, e := range list {
		if _, ok := e.(*pyjson.OrderedMap); !ok {
			return nil, malformed()
		}
		values := get(e, "values")
		raw, ok := values.([]any)
		if values != nil && !ok {
			return nil, malformed()
		}
		floats := make([]any, len(raw))
		for j, v := range raw {
			f, _, ok := number(v)
			if !ok {
				return nil, malformed()
			}
			floats[j] = f
		}
		var err error
		if out[i], err = normalize(floats); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func malformed() error {
	return remote.Raise("ValidationError", "Gemini answered in an unexpected form")
}

func (g *gemini) inlineData(data []byte, mime string) *pyjson.OrderedMap {
	key := "inlineData"
	if g.path != "" {
		key = "inline_data"
	}
	return object(key, object("data", base64.URLEncoding.EncodeToString(data), "mime_type", mime))
}

func (g *gemini) EmbedDocuments(ctx context.Context, items []kb.Input) ([][]float64, error) {
	contents := make([]any, len(items))
	for i, in := range items {
		part := object("text", documentText(in.Text, in.Title))
		if in.Modality != kb.Text {
			part = g.inlineData(in.Data, in.MIME)
		}
		contents[i] = object("parts", []any{part})
	}
	return g.embed(ctx, contents)
}

func (g *gemini) EmbedQuery(ctx context.Context, q kb.QueryInput) ([]float64, error) {
	parts := []any{}
	if t := deref(q.Text); t != "" {
		parts = append(parts, object("text", queryPrefix+t))
	}
	if q.Image != nil {
		parts = append(parts, g.inlineData(q.Image, sniffImageMIME(q.Image)))
	}
	if q.Video != nil {
		parts = append(parts, g.inlineData(q.Video, videoMIME))
	}
	vecs, err := g.embed(ctx, []any{object("parts", parts)})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

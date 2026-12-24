// Package embed is the embedder of knowledge banks (hindsight_api/knowledge/embedders.py): one space for texts,
// images and videos, chosen with HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER.
package embed

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const (
	defaultLocalModel  = "google/embeddinggemma-2"
	defaultGeminiModel = "gemini-embedding-2"
	defaultVoyageModel = "voyage-multimodal-3.5"
	defaultCohereModel = "embed-v4.0"

	queryPrefix = "task: search result | query: "
	probe       = "dimension probe"
	videoMIME   = "video/mp4"
)

// UnavailableError: the configured embedder does not exist in this server.
type UnavailableError struct{ Provider string }

func (e *UnavailableError) Error() string {
	return fmt.Sprintf("HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=%s is not available: the model (EmbeddingGemma 2) only runs in Hindsight's "+
		"Python server. Set HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER to gemini, vertex, voyage, cohere, openai or text to use knowledge banks. "+
		"Vectors of different models cannot be mixed, so banks filled with %s need to be ingested again", e.Provider, e.Provider)
}

func valueError(format string, args ...any) error {
	return &pyerrors.Error{Class: "ValueError", Msg: fmt.Sprintf(format, args...)}
}

// New is create_knowledge_embedder. It makes no request. memory is the memory banks' initialized client, which the text
// provider uses unless environ configures one with HINDSIGHT_API_KB_TEXT_EMBEDDINGS_*. The local provider is built, but
// its calls answer with an *UnavailableError.
func New(s *config.StaticConfig, environ []string, memory *embeddings.Client) (kb.Embedder, error) {
	provider := s.KBEmbeddingsProvider
	model := func(def string) string { return cmp.Or(deref(s.KBEmbeddingsModel), def) }
	switch provider {
	case "local":
		return &unavailable{info{provider, model(defaultLocalModel), []kb.Modality{kb.Text, kb.Image, kb.Audio, kb.Video}}}, nil
	case "gemini", "vertex":
		return newGemini(s, environ, info{provider, model(defaultGeminiModel), []kb.Modality{kb.Text, kb.Image, kb.Audio, kb.Video}})
	case "voyage":
		key, err := requiredKey(cmp.Or(deref(s.KBEmbeddingsAPIKey), lookup(environ, "VOYAGE_API_KEY")), provider, " (or VOYAGE_API_KEY)")
		if err != nil {
			return nil, err
		}
		url := strings.TrimRight(cmp.Or(deref(s.KBEmbeddingsBaseURL), "https://api.voyageai.com/v1"), "/") + "/multimodalembeddings"
		return &voyage{newRemote(s, info{provider, model(defaultVoyageModel), []kb.Modality{kb.Text, kb.Image, kb.Video}}, url, key)}, nil
	case "cohere":
		key, err := requiredKey(cmp.Or(deref(s.KBEmbeddingsAPIKey), deref(s.EmbeddingsCohereAPIKey)), provider, " (or the memory banks' Cohere key)")
		if err != nil {
			return nil, err
		}
		url := strings.TrimRight(cmp.Or(deref(s.KBEmbeddingsBaseURL), "https://api.cohere.com/v2"), "/") + "/embed"
		return &cohere{newRemote(s, info{provider, model(defaultCohereModel), []kb.Modality{kb.Text, kb.Image}}, url, key)}, nil
	case "openai":
		if deref(s.KBEmbeddingsBaseURL) == "" || deref(s.KBEmbeddingsModel) == "" {
			return nil, valueError("HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=openai needs " +
				"HINDSIGHT_API_KB_EMBEDDINGS_BASE_URL and HINDSIGHT_API_KB_EMBEDDINGS_MODEL")
		}
		modalities := []kb.Modality{kb.Text}
		for _, m := range []kb.Modality{kb.Image, kb.Audio, kb.Video} {
			if slices.Contains(strings.Split(s.KBEmbeddingsModalities, ","), string(m)) {
				modalities = append(modalities, m)
			}
		}
		url := strings.TrimRight(*s.KBEmbeddingsBaseURL, "/") + "/embeddings"
		return &openai{newRemote(s, info{provider, *s.KBEmbeddingsModel, modalities}, url, deref(s.KBEmbeddingsAPIKey))}, nil
	case "text":
		return newText(environ, memory)
	}
	return nil, valueError("Unknown HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER '%s'. Expected local, gemini, vertex, voyage, cohere, openai or text.", provider)
}

// Check reports what would stop knowledge banks from working, without a request.
func Check(s *config.StaticConfig, environ []string) error {
	e, err := New(s, environ, nil)
	if err != nil {
		return err
	}
	if _, ok := e.(*unavailable); ok {
		return &UnavailableError{Provider: e.Provider()}
	}
	return nil
}

func requiredKey(key, provider, or string) (string, error) {
	if key == "" {
		return "", valueError("HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER=%s needs HINDSIGHT_API_KB_EMBEDDINGS_API_KEY%s", provider, or)
	}
	return key, nil
}

type info struct {
	provider, model string
	modalities      []kb.Modality
}

func (i info) Provider() string { return i.provider }
func (i info) Model() string    { return i.model }

func (i info) Modalities() map[kb.Modality]bool {
	out := make(map[kb.Modality]bool, len(i.modalities))
	for _, m := range i.modalities {
		out[m] = true
	}
	return out
}

// supports refuses a passage the model does not embed.
func (i info) supports(m kb.Modality) error {
	if !slices.Contains(i.modalities, m) {
		return &kb.UnsupportedModalityError{Msg: fmt.Sprintf("%s does not embed %s", i.model, m)}
	}
	return nil
}

// require refuses a query medium the model does not embed.
func (i info) require(q kb.QueryInput) error {
	if q.Image != nil && i.supports(kb.Image) != nil {
		return &kb.UnsupportedModalityError{Msg: i.model + " does not embed images"}
	}
	if q.Video != nil && i.supports(kb.Video) != nil {
		return &kb.UnsupportedModalityError{Msg: i.model + " does not embed videos"}
	}
	return nil
}

type unavailable struct{ info }

func (u *unavailable) Dimension(context.Context) (int, error) {
	return 0, &UnavailableError{Provider: u.provider}
}

func (u *unavailable) EmbedDocuments(context.Context, []kb.Input) ([][]float64, error) {
	return nil, &UnavailableError{Provider: u.provider}
}

func (u *unavailable) EmbedQuery(context.Context, kb.QueryInput) ([]float64, error) {
	return nil, &UnavailableError{Provider: u.provider}
}

func documentText(text, title *string) string {
	return fmt.Sprintf("title: %s | text: %s", cmp.Or(deref(title), "none"), deref(text))
}

// mediaPrompt is the asset's name and tags for its own input; "" when it has neither.
func mediaPrompt(item kb.Input) string {
	title := deref(item.Title)
	if title == "" && len(item.Tags) == 0 {
		return ""
	}
	tags := ""
	if len(item.Tags) > 0 {
		tags = " | tags: " + strings.Join(item.Tags, ", ")
	}
	return fmt.Sprintf("title: %s%s | text: ", cmp.Or(title, "none"), tags)
}

// titled puts the file name on top of a text, for models without a prompt template.
func titled(item kb.Input) string {
	if t := deref(item.Title); t != "" {
		return t + "\n\n" + deref(item.Text)
	}
	return deref(item.Text)
}

func mediaCaption(item kb.Input) string {
	parts := slices.DeleteFunc([]string{deref(item.Title), strings.Join(item.Tags, ", ")}, func(s string) bool { return s == "" })
	return strings.Join(parts, " | ")
}

func sniffImageMIME(data []byte) string {
	switch s := string(data[:min(len(data), 12)]); {
	case strings.HasPrefix(s, "\xff\xd8\xff"):
		return "image/jpeg"
	case strings.HasPrefix(s, "RIFF") && s[min(len(s), 8):] == "WEBP":
		return "image/webp"
	}
	return "image/png"
}

// oneMediumEach is a query with an image and a video for a model that takes one medium per input: the text with each,
// then the normalized mean.
func oneMediumEach(ctx context.Context, e kb.Embedder, q kb.QueryInput) ([]float64, error) {
	var a, b []float64
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) {
		a, err = e.EmbedQuery(ctx, kb.QueryInput{Text: q.Text, Image: q.Image})
		return err
	})
	g.Go(func() (err error) {
		b, err = e.EmbedQuery(ctx, kb.QueryInput{Text: q.Text, Video: q.Video})
		return err
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	if len(a) != len(b) {
		than := "shorter"
		if len(b) > len(a) {
			than = "longer"
		}
		return nil, valueError("zip() argument 2 is %s than argument 1", than)
	}
	sum := make([]any, len(a))
	for i := range a {
		sum[i] = a[i] + b[i]
	}
	return normalize(sum)
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

func lookup(environ []string, name string) (v string) {
	for _, kv := range environ {
		if x, ok := strings.CutPrefix(kv, name+"="); ok {
			v = x
		}
	}
	return v
}

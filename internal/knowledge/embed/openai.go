package embed

import (
	"context"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	mediaConcurrency = 4 // media requests in flight per call
	textConcurrency  = 8 // text batches in flight per call, beside the media

	// A text batch holds up to batchSize times batchUnitChars characters, in at most maxBatchInputs texts.
	batchUnitChars = 800
	maxBatchInputs = 64
)

// openai is any OpenAI-compatible /v1/embeddings server. Texts go as input, in batches; an image or a video goes as
// chat-style messages, one per request, the way vLLM takes them.
type openai struct{ *remoteAPI }

func (o *openai) Dimension(ctx context.Context) (int, error) { return o.dimensionOf(ctx, o) }

func (o *openai) post(ctx context.Context, body *pyjson.OrderedMap, expected int) ([][]float64, error) {
	if o.dims != 0 {
		body.Set("dimensions", int64(o.dims))
	}
	answer, err := o.request(ctx, body)
	if err != nil {
		return nil, err
	}
	return o.rows(answer, expected)
}

func (o *openai) embedOne(ctx context.Context, body *pyjson.OrderedMap) ([]float64, error) {
	vecs, err := o.post(ctx, body, 1)
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

func (o *openai) messages(content []any) *pyjson.OrderedMap {
	return object("model", o.model, "messages", []any{object("role", "user", "content", content)})
}

func (o *openai) embedMedia(ctx context.Context, in kb.Input) ([]float64, error) {
	var content []any
	if prompt := mediaPrompt(in); prompt != "" {
		content = append(content, textPart(prompt))
	}
	body := o.messages(append(content, urlPart(string(in.Modality)+"_url", in.Data, in.MIME)))
	if n := deref(in.ImageTokens); n != 0 {
		body.Set("image_tokens", int64(n))
	}
	return o.embedOne(ctx, body)
}

func (o *openai) EmbedDocuments(ctx context.Context, items []kb.Input) ([][]float64, error) {
	for _, in := range items {
		if err := o.supports(in.Modality); err != nil {
			return nil, err
		}
	}
	out := make([][]float64, len(items))
	g, ctx := errgroup.WithContext(ctx)
	texts, media := make(chan struct{}, textConcurrency), make(chan struct{}, mediaConcurrency)
	run := func(slots chan struct{}, job func() error) {
		g.Go(func() error {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
				defer kb.Timed(ctx, "embed.request")()
				return job()
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}
	for _, b := range textBatches(items, o.batchSize) {
		run(texts, func() error {
			vecs, err := o.post(ctx, object("model", o.model, "input", b.texts), len(b.at))
			for i, v := range vecs {
				out[b.at[i]] = v
			}
			return err
		})
	}
	for i, in := range items {
		if in.Modality != kb.Text {
			run(media, func() (err error) { out[i], err = o.embedMedia(ctx, in); return err })
		}
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

type textBatch struct {
	at    []int
	texts []any
}

func textBatches(items []kb.Input, batchSize int) []textBatch {
	var out []textBatch
	var b textBatch
	size := 0
	for i, in := range items {
		if in.Modality != kb.Text {
			continue
		}
		text := documentText(in.Text, in.Title)
		n := utf8.RuneCountInString(text)
		if len(b.at) > 0 && (size+n > batchSize*batchUnitChars || len(b.at) >= maxBatchInputs) {
			out = append(out, b)
			b, size = textBatch{}, 0
		}
		b.at, b.texts = append(b.at, i), append(b.texts, text)
		size += n
	}
	if len(b.at) > 0 {
		out = append(out, b)
	}
	return out
}

func (o *openai) EmbedQuery(ctx context.Context, q kb.QueryInput) ([]float64, error) {
	if q.Image == nil && q.Video == nil {
		return o.embedOne(ctx, object("model", o.model, "input", []any{queryPrefix + deref(q.Text)}))
	}
	if err := o.require(q); err != nil {
		return nil, err
	}
	if q.Image != nil && q.Video != nil {
		return oneMediumEach(ctx, o, q)
	}
	var content []any
	if q.Image != nil {
		content = append(content, urlPart("image_url", q.Image, sniffImageMIME(q.Image)))
	} else {
		content = append(content, urlPart("video_url", q.Video, videoMIME))
	}
	if t := deref(q.Text); t != "" {
		content = append(content, textPart(queryPrefix+t))
	}
	return o.embedOne(ctx, o.messages(content))
}

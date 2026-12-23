package embed

import (
	"context"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// voyage is Voyage's multimodal API: texts, images and MP4 videos, mixed in one input.
// https://docs.voyageai.com/reference/multimodal-embeddings-api
type voyage struct{ *remoteAPI }

func (v *voyage) Dimension(ctx context.Context) (int, error) { return v.dimensionOf(ctx, v) }

func mediaBase64(kind string, data []byte, mime string) *pyjson.OrderedMap {
	return object("type", kind, kind, dataURL(data, mime))
}

func (v *voyage) embed(ctx context.Context, inputs []any, inputType string) ([][]float64, error) {
	out := make([][]float64, 0, len(inputs))
	for chunk := range slices.Chunk(inputs, v.batchSize) {
		body := object("model", v.model, "input_type", inputType, "inputs", chunk)
		if v.dims != 0 {
			body.Set("output_dimension", int64(v.dims))
		}
		answer, err := v.request(ctx, body)
		if err != nil {
			return nil, err
		}
		vecs, err := v.rows(answer, len(chunk))
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

func (v *voyage) EmbedDocuments(ctx context.Context, items []kb.Input) ([][]float64, error) {
	inputs := make([]any, len(items))
	for i, in := range items {
		if err := v.supports(in.Modality); err != nil {
			return nil, err
		}
		if in.Modality == kb.Text {
			inputs[i] = object("content", []any{textPart(titled(in))})
			continue
		}
		inputs[i] = object("content", captioned(in, mediaBase64(string(in.Modality)+"_base64", in.Data, in.MIME)))
	}
	return v.embed(ctx, inputs, "document")
}

func (v *voyage) EmbedQuery(ctx context.Context, q kb.QueryInput) ([]float64, error) {
	content := queryText(q)
	if q.Image != nil {
		content = append(content, mediaBase64("image_base64", q.Image, sniffImageMIME(q.Image)))
	}
	if q.Video != nil {
		content = append(content, mediaBase64("video_base64", q.Video, videoMIME))
	}
	vecs, err := v.embed(ctx, []any{object("content", content)}, "query")
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

// cohere is Cohere Embed v4: texts and images. https://docs.cohere.com/reference/embed
type cohere struct{ *remoteAPI }

const cohereMaxInputs = 96

func (c *cohere) Dimension(ctx context.Context) (int, error) { return c.dimensionOf(ctx, c) }

// embed sends full batches of texts, and batches of the configured size when there is an image among the inputs.
func (c *cohere) embed(ctx context.Context, inputs []any, onlyText bool, inputType string) ([][]float64, error) {
	size := cohereMaxInputs
	if !onlyText {
		size = min(c.batchSize, cohereMaxInputs)
	}
	out := make([][]float64, 0, len(inputs))
	for chunk := range slices.Chunk(inputs, size) {
		body := object("model", c.model, "input_type", inputType, "embedding_types", []any{"float"}, "inputs", chunk)
		if c.dims != 0 {
			body.Set("output_dimension", int64(c.dims))
		}
		answer, err := c.request(ctx, body)
		if err != nil {
			return nil, err
		}
		byType, err := item(answer, "embeddings")
		if err != nil {
			return nil, err
		}
		raw, err := item(byType, "float")
		if err != nil {
			return nil, err
		}
		vecs, err := c.vectors(raw, len(chunk))
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

func (c *cohere) EmbedDocuments(ctx context.Context, items []kb.Input) ([][]float64, error) {
	inputs, onlyText := make([]any, len(items)), true
	for i, in := range items {
		if err := c.supports(in.Modality); err != nil {
			return nil, err
		}
		if in.Modality == kb.Text {
			inputs[i] = object("content", []any{textPart(titled(in))})
			continue
		}
		onlyText = false
		inputs[i] = object("content", captioned(in, urlPart("image_url", in.Data, in.MIME)))
	}
	return c.embed(ctx, inputs, onlyText, "search_document")
}

func (c *cohere) EmbedQuery(ctx context.Context, q kb.QueryInput) ([]float64, error) {
	if err := c.require(q); err != nil {
		return nil, err
	}
	content := queryText(q)
	if q.Image != nil {
		content = append(content, urlPart("image_url", q.Image, sniffImageMIME(q.Image)))
	}
	vecs, err := c.embed(ctx, []any{object("content", content)}, q.Image == nil, "search_query")
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

func queryText(q kb.QueryInput) []any {
	if t := deref(q.Text); t != "" {
		return []any{textPart(t)}
	}
	return []any{}
}

func captioned(in kb.Input, media *pyjson.OrderedMap) []any {
	if caption := mediaCaption(in); caption != "" {
		return []any{textPart(caption), media}
	}
	return []any{media}
}

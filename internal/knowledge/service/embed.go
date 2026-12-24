package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

// What a PDF page is embedded at (knowledge/media.py).
const (
	pdfPageImageTokens = 560
	pdfBandImageTokens = 280
	pdfTextUnitTokens  = 128
)

// embedding is one vector of a passage; role "" is its primary one.
type embedding struct {
	role  string
	n     int
	input kb.Input
}

func textVectors(role string, texts []string, title *string) []embedding {
	out := make([]embedding, len(texts))
	for n, t := range texts {
		out[n] = embedding{role, n, kb.Input{Modality: kb.Text, Text: &t, Title: title}}
	}
	return out
}

// vectorsToEmbed are the vectors one passage is stored as. A PDF page: its image, its bands, its text in units and in
// sentences, or with a text-only model its text layer alone. Anything else: one vector, with a media file's name
// and tags in the same input, and a text's window.
func (b *batch) vectorsToEmbed(draft *kb.Draft, document *kb.Document, title *string) []embedding {
	embeds := b.embedder.Modalities()
	isPage := draft.Page != nil && document.MediaType == kb.MediaDocument && draft.Modality == kb.Image
	if isPage && !embeds[kb.Image] {
		text := deref(draft.EmbedText)
		if text == "" {
			text = deref(draft.Text)
		}
		out := []embedding{{input: kb.Input{Modality: kb.Text, Text: &text, Title: title}}}
		return append(out, b.pageText(text, title)...)
	}
	if isPage {
		tokens, bandTokens := pdfPageImageTokens, pdfBandImageTokens
		out := []embedding{{input: kb.Input{Modality: kb.Image, Data: draft.Data, MIME: draft.MIME, Title: title, ImageTokens: &tokens}}}
		for n, band := range draft.Bands {
			out = append(out, embedding{"band", n, kb.Input{Modality: kb.Image, Data: band, MIME: "image/png", ImageTokens: &bandTokens}})
		}
		if embeds[kb.Text] {
			out = append(out, b.pageText(deref(draft.EmbedText), title)...)
		}
		return out
	}
	in := kb.Input{Modality: draft.Modality, Text: draft.Text, Data: draft.Data, MIME: draft.MIME, Title: title}
	if draft.Modality != kb.Text {
		in.Tags = embeddedTags(document.Tags, b.excludeTags)
	}
	if draft.Modality == kb.Image {
		in.ImageTokens = b.imageTokens
	}
	out := []embedding{{input: in}}
	if deref(draft.WindowText) != "" {
		out = append(out, embedding{"window", 0, kb.Input{Modality: kb.Text, Text: draft.WindowText, Title: title}})
	}
	return out
}

func (b *batch) pageText(text string, title *string) []embedding {
	if text == "" {
		return nil
	}
	return append(textVectors("unit", b.s.Media.PackLines(b.enc, text, pdfTextUnitTokens), title),
		textVectors("sentence", b.s.Media.Sentences(b.enc, text), title)...)
}

// inputKey is equal for equal inputs: the passages of one window share its input, which is embedded once.
func inputKey(in kb.Input) string {
	var b strings.Builder
	field := func(p *string) {
		if p == nil {
			b.WriteString("-;")
			return
		}
		_, _ = fmt.Fprintf(&b, "%d:%s;", len(*p), *p)
	}
	modality := string(in.Modality)
	field(&modality)
	field(in.Text)
	field(&in.MIME)
	field(in.Title)
	for _, t := range in.Tags {
		field(&t)
	}
	if in.Data != nil {
		_, _ = fmt.Fprintf(&b, "|%x", sha256.Sum256(in.Data))
	}
	if in.ImageTokens != nil {
		_, _ = fmt.Fprintf(&b, "|%d", *in.ImageTokens)
	}
	return b.String()
}

func (b *batch) embed(ctx context.Context, plans [][]embedding) ([][]float64, error) {
	defer kb.Timed(ctx, "embed")()
	place := map[string]int{}
	var unique []kb.Input
	var order []int
	for _, plan := range plans {
		for _, e := range plan {
			key := inputKey(e.input)
			at, ok := place[key]
			if !ok {
				at = len(unique)
				place[key] = at
				unique = append(unique, e.input)
			}
			order = append(order, at)
		}
	}
	vectors, err := b.embedder.EmbedDocuments(ctx, unique)
	if err != nil {
		return nil, err
	}
	if len(vectors) != len(unique) {
		return nil, &kb.MediaError{Msg: fmt.Sprintf("the embedder answered %d vectors for %d inputs", len(vectors), len(unique))}
	}
	out := make([][]float64, len(order))
	for i, at := range order {
		out[i] = vectors[at]
	}
	return out, nil
}

// embedRound embeds one round of passages in one call and hands each to its document. A ValueError is narrowed to the
// documents it comes from by embedding each one's share alone. Files are written in the background.
func (b *batch) embedRound(ctx context.Context, passages []queuedPassage) error {
	var live []queuedPassage
	for _, p := range passages {
		if b.errOf(p.doc) == nil {
			live = append(live, p)
		}
	}
	if len(live) == 0 {
		return nil
	}
	plans := make([][]embedding, len(live))
	for i, p := range live {
		plans[i] = b.vectorsToEmbed(p.draft, &p.doc.document, p.doc.title)
	}
	vectors, err := b.embed(ctx, plans)
	if err != nil {
		if !IsValueError(err) {
			return err
		}
		return b.narrow(ctx, live, err)
	}
	keys := make([]*string, len(live))
	for i, p := range live {
		if p.draft.Data != nil {
			key := fmt.Sprintf("%s%d.%s", p.doc.mediaPrefix, p.index, mediaExtension(p.draft.MIME))
			keys[i] = &key
			if err := b.writeFile(ctx, p.doc, key, p.draft.Data); err != nil {
				return err
			}
		}
	}
	for i, p := range live {
		plan := plans[i]
		mine := vectors[:len(plan)]
		vectors = vectors[len(plan):]
		b.keep(p, keys[i], plan, mine)
	}
	return nil
}

func (b *batch) narrow(ctx context.Context, live []queuedPassage, cause error) error {
	docs := documentsOf(live)
	if len(docs) == 1 {
		b.fail(docs[0], cause)
		return nil
	}
	for _, d := range docs {
		var share []queuedPassage
		for _, p := range live {
			if p.doc == d {
				share = append(share, p)
			}
		}
		if err := b.embedRound(ctx, share); err != nil {
			return err
		}
	}
	return nil
}

func (b *batch) keep(p queuedPassage, key *string, plan []embedding, vectors [][]float64) {
	passage := kb.Passage{
		Index: p.index, Modality: p.draft.Modality, Text: p.draft.Text, Page: p.draft.Page, StartMS: p.draft.StartMS, EndMS: p.draft.EndMS,
		MediaKey: key, Embedding: vectors[0], ViewOf: p.draft.ViewOf,
	}
	for i, e := range plan[1:] {
		passage.ExtraVectors = append(passage.ExtraVectors, kb.RoleVector{Role: e.role, N: e.n, Embedding: vectors[i+1]})
	}
	delta := passageBytes(p.draft, vectors) - p.cost
	b.budget.adjust(delta)
	b.mu.Lock()
	defer b.mu.Unlock()
	p.doc.reserved += delta
	p.doc.done[p.index] = passage
}

// writeFile stores a passage's file in the background. The slot is taken first, so writes that fall behind hold the
// round back; the key is noted first, so a failed write's siblings are still cleaned up.
func (b *batch) writeFile(ctx context.Context, d *inFlight, key string, data []byte) error {
	b.mu.Lock()
	d.mediaKeys = append(d.mediaKeys, key)
	b.mu.Unlock()
	done := kb.Timed(ctx, "media.wait_slot")
	err := b.fileSlots.take(ctx)
	done()
	if err != nil {
		return err
	}
	save := start(func() error {
		defer b.fileSlots.give()
		defer kb.Timed(ctx, "media.write")()
		return b.s.Files.Put(ctx, key, data)
	})
	b.mu.Lock()
	d.saves = append(d.saves, save)
	b.mu.Unlock()
	return nil
}

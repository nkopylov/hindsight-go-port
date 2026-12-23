package tools

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/present"
)

const documentsNote = "These documents come from the knowledge banks linked to this memory bank: authoritative product " +
	"documentation. When a document and a memory disagree, the document is right; answer from the document " +
	"and say the memory is outdated."

func configList(cfg *pyjson.OrderedMap, key string) []string {
	v, _ := cfg.Get(key)
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// linkedDocuments searches the knowledge banks of the bank's configuration, on the caller's behalf.
func (t *Tools) linkedDocuments(ctx context.Context, rc *engine.RequestContext, bankID, query string, cfg *pyjson.OrderedMap, o RecallOptions) []knowledge.LinkedHit {
	filters := kb.Filters{MediaTypes: configList(cfg, "reflect_kb_search_media_types")}
	if apply, ok := cfg.Get("reflect_kb_search_apply_tags"); !ok || pyval.Truthy(apply) {
		filters.Tags, filters.TagsMatch, filters.TagGroups = o.Tags, o.match(), o.TagGroups
	}
	return t.Knowledge.DocumentsForMemoryBank(ctx, rc, bankID, configList(cfg, "knowledge_banks"), query, o.MaxTokens, filters)
}

// setDocuments puts the linked documents into a recall result and returns the pictures they name.
func (t *Tools) setDocuments(ctx context.Context, rc *engine.RequestContext, out *pyjson.OrderedMap, hits []knowledge.LinkedHit, maxPictures int) []knowledge.Picture {
	byHit := t.Knowledge.Pictures(ctx, rc, hits, maxPictures)
	var pictures []knowledge.Picture
	docs := make([]any, len(hits))
	for i, h := range hits {
		d, p := &h.Item.Hit.Document, &h.Item.Hit.Passage
		text := h.Item.Text()
		if text == "" {
			text = "[" + string(d.MediaType) + " passage: no text]"
		}
		m := pyjson.NewOrderedMap()
		m.Set("source", h.Source())
		m.Set("document_id", d.ID)
		m.Set("page", intOpt(p.Page))
		m.Set("start_ms", intOpt(p.StartMS))
		m.Set("end_ms", intOpt(p.EndMS))
		m.Set("media_type", string(d.MediaType))
		m.Set("text", text)
		if picture, ok := byHit[i]; ok {
			m.Set("picture", picture.Label)
			pictures = append(pictures, picture)
		}
		docs[i] = present.PruneNulls(m)
	}
	out.Set("documents_note", documentsNote)
	out.Set("documents", docs)
	return pictures
}

func intOpt(n *int) any {
	if n == nil {
		return nil
	}
	return *n
}

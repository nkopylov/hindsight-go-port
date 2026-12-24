package handlers

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

func (s *Server) attachments() *attachments.Service { return attachments.New(s.d.Engine, s.banks) }

// attachmentModels are stored attachments as the API lists them; nil when there are none.
func attachmentModels(bankID string, stored []pg.Attachment) *[]apiresp.ChunkAttachment {
	if len(stored) == 0 {
		return nil
	}
	bank := strings.ReplaceAll(url.QueryEscape(bankID), "+", "%20")
	out := make([]apiresp.ChunkAttachment, len(stored))
	for i, a := range stored {
		out[i] = apiresp.ChunkAttachment{ID: a.ShortID, Hash: a.Hash, Kind: a.Kind, MediaType: a.MediaType, ByteSize: int(a.ByteSize),
			Filename: a.Filename, URL: "/v1/default/banks/" + bank + "/attachments/" + a.ShortID}
	}
	return &out
}

func attachmentObjects(bankID string, stored []pg.Attachment) []any {
	models := attachmentModels(bankID, stored)
	if models == nil {
		return nil
	}
	out := make([]any, len(*models))
	for i, a := range *models {
		m := pyjson.NewOrderedMap()
		m.Set("id", a.ID)
		m.Set("hash", a.Hash)
		m.Set("kind", a.Kind)
		m.Set("media_type", a.MediaType)
		m.Set("byte_size", int64(a.ByteSize))
		m.Set("filename", nil)
		if a.Filename != nil {
			m.Set("filename", *a.Filename)
		}
		m.Set("url", a.URL)
		out[i] = m
	}
	return out
}

// attachToMemories adds "attachments" to memory objects, those each one came from.
func (s *Server) attachToMemories(ctx context.Context, rc *engine.RequestContext, bankID string, items []*pyjson.OrderedMap) error {
	var ids, observations []string
	for _, m := range items {
		id := field(m, "id")
		if id == "" {
			continue
		}
		ids = append(ids, id)
		if t := field(m, "fact_type"); t == "observation" || t == "" && field(m, "type") == "observation" {
			observations = append(observations, id)
		}
	}
	found, err := s.attachments().ForMemories(ctx, rc, bankID, ids, observations)
	if err != nil {
		return err
	}
	for _, m := range items {
		if l := attachmentObjects(bankID, found[field(m, "id")]); l != nil {
			m.Set("attachments", l)
		}
	}
	return nil
}

func field(m *pyjson.OrderedMap, key string) string {
	v, _ := m.Get(key)
	s, _ := v.(string)
	return s
}

// getAttachment serves the bytes of an attachment; one that is missing and a bank that is both answer 404.
func (s *Server) getAttachment(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["attachment_id"].(string)
	if s.d.Engine == nil {
		errmap.Write(w, errmap.New(http.StatusNotFound, "Attachment not found"))
		return
	}
	a, err := s.attachments().Fetch(r.Context(), RequestContext(r), bankID, id)
	if err == nil && a == nil {
		err = errmap.New(http.StatusNotFound, "Attachment not found")
	}
	if err != nil {
		WriteError(w, err, "GET /v1/default/banks/"+bankID+"/attachments/"+id)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	mediaType := a.MediaType
	if strings.HasPrefix(mediaType, "text/") {
		mediaType += "; charset=utf-8"
	}
	errmap.WriteBody(w, http.StatusOK, mediaType, a.Data)
}

// canonicalContent is a request's content, a string or a list of content blocks, as text and
// attachments. allowed are the placeholders the text may keep.
func (s *Server) canonicalContent(content any, allowed map[string]bool, path, limitPath string) (attachments.Content, error) {
	if text, ok := content.(string); ok {
		return attachments.Content{Text: attachments.Neutralize(text, allowed)}, nil
	}
	list, _ := content.([]any)
	blocks := make([]attachments.Block, len(list))
	for i, v := range list {
		b, _ := v.(*binding.Model)
		blocks[i].Kind = field(b.Fields, "type")
		if blocks[i].Kind == "text" {
			blocks[i].Text = field(b.Fields, "text")
			continue
		}
		src, _ := b.Fields.Get("source")
		source, _ := src.(*binding.Model)
		blocks[i].MediaType, blocks[i].Data = field(source.Fields, "media_type"), field(source.Fields, "data")
		if name, _ := b.Fields.Get("filename"); name != nil {
			n, _ := name.(string)
			blocks[i].Filename = &n
		}
	}
	st := &s.d.Config.Static
	return attachments.Canonicalize(blocks, attachments.Limits{Count: st.RetainAttachmentMaxCount, SizeMB: st.RetainAttachmentMaxSizeMb},
		allowed, path, limitPath)
}

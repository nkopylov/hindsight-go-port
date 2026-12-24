package service

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

// maxPictureBytes is the most the strictest provider (Anthropic) takes for one picture.
const maxPictureBytes = 5 * 1024 * 1024

// Picture is an image a model can be shown.
type Picture struct {
	Label     string
	MediaType string
	Data      []byte
}

// Pictures are the pictures behind the first limit image and PDF-page hits, by the hit's place in hits. One that cannot
// be read, or is too big, is left out.
func (s *Service) Pictures(ctx context.Context, rc *engine.RequestContext, hits []LinkedHit, limit int) map[int]Picture {
	out := map[int]Picture{}
	ctx = engine.Authorized(ctx)
	for i, h := range hits {
		d, p := &h.Item.Hit.Document, &h.Item.Hit.Passage
		if len(out) >= limit {
			break
		}
		if deref(p.MediaKey) == "" || d.MediaType != kb.MediaImage && d.MediaType != kb.MediaDocument {
			continue
		}
		mediaType, data, err := s.passageImage(ctx, rc, h.BankID, d.ID, p.Index)
		if err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Knowledge picture %s/%s#%d not read: %s", h.BankID, d.ID, p.Index, pyRepr(err)))
			continue
		}
		if data == nil || len(data) > maxPictureBytes {
			continue
		}
		label := "Picture of " + h.Source()
		if p.Page != nil {
			label = fmt.Sprintf("%s, page %d", label, *p.Page)
		}
		out[i] = Picture{Label: label, MediaType: mediaType, Data: data}
	}
	return out
}

// passageImage reads a passage's media when it is an image; nil data when it is not.
func (s *Service) passageImage(ctx context.Context, rc *engine.RequestContext, bankID, documentID string, index int) (string, []byte, error) {
	own := *rc // Authenticate writes to it
	f, err := s.OpenPassageMedia(ctx, &own, bankID, documentID, index)
	if err != nil || !strings.HasPrefix(f.ContentType, "image/") {
		return "", nil, err
	}
	b := bytes.NewBuffer([]byte{})
	err = s.Files.CopyTo(f.Ctx, f.Key, b)
	return f.ContentType, b.Bytes(), err
}

// Source is the document's name as a reader knows it.
func (h LinkedHit) Source() string {
	if name := deref(h.Item.Hit.Document.Filename); name != "" {
		return name
	}
	return h.Item.Hit.Document.ID
}

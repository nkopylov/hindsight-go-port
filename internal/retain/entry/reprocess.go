package entry

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/documents"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
)

// ReprocessDocument queues a replacing retain of the document's stored text with the parameters of
// its last retain, extracting again although the text has not changed; nil when there is no such
// document or it keeps no text.
func (s *Service) ReprocessDocument(ctx context.Context, rc *engine.RequestContext, docs *documents.Service, bankID, documentID string) (*AsyncResult, error) {
	if err := docs.CheckWrite(ctx, rc, bankID, documentID); err != nil {
		return nil, err
	}
	doc, err := docs.Get(ctx, rc, bankID, documentID)
	if err != nil || doc == nil || doc.OriginalText == nil || *doc.OriginalText == "" {
		return nil, err
	}
	item := pyjson.NewOrderedMap()
	item.Set("content", *doc.OriginalText)
	item.Set("document_id", documentID)
	item.Set("update_mode", "replace")
	var strategy *string
	if doc.RetainParams != nil {
		for k, v := range doc.RetainParams.All() {
			switch k {
			case "content", "document_id", "update_mode":
			case "strategy":
				if st, ok := v.(string); ok {
					strategy = &st
				}
				item.Set(k, v)
			default:
				item.Set(k, v)
			}
		}
	}
	if stored, ok := get(item, "event_date").(string); ok {
		d, err := pyiso.FromISOFormat(stored)
		if err != nil {
			return nil, err
		}
		if pyiso.IsPlaceholderDate(d) {
			item.Set("event_date", nil)
		}
	}
	item.Set("force_reextract", true)
	if len(doc.Tags) > 0 {
		item.Set("tags", strList(doc.Tags))
	}
	return s.SubmitAsyncRetain(ctx, AsyncRequest{BankID: bankID, Items: []pipeline.Item{item}, RC: rc, Strategy: strategy})
}

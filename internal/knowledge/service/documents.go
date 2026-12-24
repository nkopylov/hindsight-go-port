package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// derived are the documents an ingestion strategy split out of documentIDs, in their order.
func (s *Service) derived(ctx context.Context, bankID string, documentIDs []string) ([]string, error) {
	found, err := s.Store.DerivedDocuments(ctx, bankID, documentIDs)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range documentIDs {
		out = append(out, found[id]...)
	}
	return out, nil
}

// deleteTrees deletes documents, those split out of them to any depth, and their files.
func (s *Service) deleteTrees(ctx context.Context, bankID string, documentIDs []string) ([]kb.Document, error) {
	var all []string
	for level := documentIDs; len(level) > 0; {
		all = append(all, level...)
		var err error
		if level, err = s.derived(ctx, bankID, level); err != nil {
			return nil, err
		}
	}
	if len(all) == 0 {
		return nil, nil
	}
	keys, err := s.Store.MediaKeys(ctx, bankID, all)
	if err != nil {
		return nil, err
	}
	deleted, err := s.Store.DeleteDocuments(ctx, bankID, all)
	if err != nil {
		return nil, err
	}
	for _, d := range deleted {
		if key := deref(d.StorageKey); key != "" {
			keys = append(keys, key)
		}
	}
	s.deleteKeys(ctx, keys)
	return deleted, nil
}

// ListDocuments is a page of the bank's documents.
func (s *Service) ListDocuments(ctx context.Context, rc *engine.RequestContext, bankID string, f kb.DocumentFilter) (kb.DocumentPage, error) {
	ctx, err := s.openBank(ctx, rc, bankID, plugin.ListKnowledgeBankDocuments)
	if err != nil {
		return kb.DocumentPage{}, err
	}
	return s.Store.ListDocuments(ctx, bankID, f)
}

func (s *Service) document(ctx context.Context, bankID, documentID string) (kb.Document, error) {
	found, err := s.Store.GetDocuments(ctx, bankID, []string{documentID})
	if err != nil {
		return kb.Document{}, err
	}
	d, ok := found[documentID]
	if !ok {
		return d, documentNotFound(documentID)
	}
	return d, nil
}

func documentNotFound(id string) error { return refuse(404, "document '%s' not found", id) }

// GetDocument is the document and its passages.
func (s *Service) GetDocument(ctx context.Context, rc *engine.RequestContext, bankID, documentID string) (kb.Document, []kb.Passage, error) {
	ctx, err := s.openBank(ctx, rc, bankID, plugin.GetKnowledgeBankDocument)
	if err != nil {
		return kb.Document{}, nil, err
	}
	d, err := s.document(ctx, bankID, documentID)
	if err != nil {
		return d, nil, err
	}
	passages, err := s.Store.ListPassages(ctx, bankID, []string{documentID})
	return d, passages[documentID], err
}

// DeleteDocument deletes the document with those split out of it.
func (s *Service) DeleteDocument(ctx context.Context, rc *engine.RequestContext, bankID, documentID string) error {
	ctx, err := s.openBank(ctx, rc, bankID, plugin.DeleteKnowledgeBankDocument)
	if err != nil {
		return err
	}
	deleted, err := s.deleteTrees(ctx, bankID, []string{documentID})
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(deleted, func(d kb.Document) bool { return d.ID == documentID }) {
		return documentNotFound(documentID)
	}
	passages, tokens := 0, 0
	for _, d := range deleted {
		if d.PassageCount > 0 { // what was split was counted through its parts
			passages, tokens = passages+int(d.PassageCount), tokens+d.ContentTokens
		}
	}
	s.tellDeleted(ctx, rc, bankID, passages, tokens)
	return nil
}

func (s *Service) tellDeleted(ctx context.Context, rc *engine.RequestContext, bankID string, passages, tokens int) {
	if passages <= 0 {
		return
	}
	s.Engine.Tell(ctx, "knowledge_bank_delete", func(v plugin.OperationValidator) error {
		return v.OnKnowledgeBankDeleteComplete(ctx, &plugin.KnowledgeBankDelete{By: actor(ctx, rc), Bank: bankID, Passages: passages, ContentTokens: tokens})
	})
}

// OpenedFile is a stored file; Key reads it from Files, within the tenant of Ctx.
type OpenedFile struct {
	Ctx         context.Context
	Key         string
	ContentType string
	Filename    *string
}

// OpenFile is the document's original upload.
func (s *Service) OpenFile(ctx context.Context, rc *engine.RequestContext, bankID, documentID string) (*OpenedFile, error) {
	ctx, err := s.openBank(ctx, rc, bankID, plugin.GetKnowledgeBankDocument)
	if err != nil {
		return nil, err
	}
	d, err := s.document(ctx, bankID, documentID)
	if err != nil {
		return nil, err
	}
	if deref(d.StorageKey) == "" {
		return nil, documentNotFound(documentID)
	}
	return &OpenedFile{Ctx: ctx, Key: *d.StorageKey, ContentType: d.ContentType, Filename: d.Filename}, nil
}

// OpenPassageMedia is a passage's page image or clip.
func (s *Service) OpenPassageMedia(ctx context.Context, rc *engine.RequestContext, bankID, documentID string, index int) (*OpenedFile, error) {
	ctx, err := s.openBank(ctx, rc, bankID, plugin.GetKnowledgeBankDocument)
	if err != nil {
		return nil, err
	}
	one := kb.PassageRange{DocumentID: documentID, First: index, Last: index}
	found, err := s.Store.PassageRanges(ctx, bankID, []kb.PassageRange{one})
	if err != nil {
		return nil, err
	}
	if len(found[one]) == 0 || deref(found[one][0].MediaKey) == "" {
		return nil, refuse(404, "this passage has no media")
	}
	key := *found[one][0].MediaKey
	return &OpenedFile{Ctx: ctx, Key: key, ContentType: mediaContentType(key[strings.LastIndexByte(key, '.')+1:])}, nil
}

func mediaContentType(extension string) string {
	switch extension {
	case "png":
		return "image/png"
	case "jpg":
		return "image/jpeg"
	case "webp":
		return "image/webp"
	case "m4a":
		return "audio/mp4"
	case "mp4":
		return "video/mp4"
	}
	return "application/octet-stream"
}

// ListTags is a page of the bank's document tags; pattern is a wildcard.
func (s *Service) ListTags(ctx context.Context, rc *engine.RequestContext, bankID string, pattern *string, limit, offset int) (kb.TagPage, error) {
	ctx, err := s.openBank(ctx, rc, bankID, plugin.ListKnowledgeBankTags)
	if err != nil {
		return kb.TagPage{}, err
	}
	return s.Store.ListTags(ctx, bankID, pattern, limit, offset)
}

// Timeseries counts what was added over the last days, per trunc ("hour" or "day").
func (s *Service) Timeseries(ctx context.Context, rc *engine.RequestContext, bankID string, days int, trunc string, mediaType *string) ([]kb.TimeBucket, error) {
	ctx, err := s.openBank(ctx, rc, bankID, plugin.GetKnowledgeBank)
	if err != nil {
		return nil, err
	}
	since := s.Engine.Clock.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
	return s.Store.Timeseries(ctx, bankID, since, trunc, mediaType)
}

// ListOperations is a page of the bank's background operations and the number matching.
func (s *Service) ListOperations(ctx context.Context, rc *engine.RequestContext, bankID string, o operations.ListOptions) (int64, []operations.Operation, error) {
	ctx, err := s.openBankWithoutVectors(ctx, rc, bankID, plugin.ListKnowledgeBankOperations)
	if err != nil {
		return 0, nil, err
	}
	return s.Operations.List(engine.Authorized(ctx), rc, bankID, o)
}

// GetOperation is one operation's state.
func (s *Service) GetOperation(ctx context.Context, rc *engine.RequestContext, bankID, operationID string, includePayload bool) (*operations.Status, error) {
	ctx, err := s.openBankWithoutVectors(ctx, rc, bankID, plugin.GetKnowledgeBankOperation)
	if err != nil {
		return nil, err
	}
	return s.Operations.Get(engine.Authorized(ctx), rc, bankID, operationID, includePayload)
}

// CancelOperation cancels a pending or running operation and answers what was done.
func (s *Service) CancelOperation(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (string, error) {
	return s.changeOperation(ctx, rc, bankID, operationID, plugin.CancelKnowledgeBankOperation, s.Operations.Cancel)
}

// RetryOperation queues a failed or cancelled operation again.
func (s *Service) RetryOperation(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (string, error) {
	return s.changeOperation(ctx, rc, bankID, operationID, plugin.RetryKnowledgeBankOperation, s.Operations.Retry)
}

// DeleteOperation deletes a finished operation's record.
func (s *Service) DeleteOperation(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (string, error) {
	return s.changeOperation(ctx, rc, bankID, operationID, plugin.DeleteKnowledgeBankOperation, s.Operations.Delete)
}

func (s *Service) changeOperation(ctx context.Context, rc *engine.RequestContext, bankID, operationID string,
	op plugin.KnowledgeBankWrite, change func(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (string, error)) (string, error) {
	ctx, err := s.openBankWithoutVectors(ctx, rc, bankID, op)
	if err != nil {
		return "", err
	}
	message, err := change(engine.Authorized(ctx), rc, bankID, operationID)
	var missing *operations.NotFoundError
	if errors.As(err, &missing) || err != nil && IsValueError(err) {
		return "", refuse(404, "%s", err)
	}
	return message, err
}

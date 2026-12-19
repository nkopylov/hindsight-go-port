package entry

import (
	"context"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
)

// RetainOutbox is the retain.completed callback for items: one event per item, written on the
// retain's own transaction. The event time is taken now; an item with a document id carries the
// document's unit count as that transaction sees it. An empty operationID gets a random event
// operation id. Nil without a webhook manager.
func (s *Service) RetainOutbox(bankID string, items []pipeline.Item, operationID string) pipeline.OutboxFunc {
	return s.retainOutbox(bankID, items, operationID, nil)
}

// retainOutbox is RetainOutbox where itemOperationIDs, when it names one operation per item,
// gives each item's event its own operation id (a folded execution).
func (s *Service) retainOutbox(bankID string, items []pipeline.Item, operationID string, itemOperationIDs []string) pipeline.OutboxFunc {
	m := s.Webhooks
	if m == nil {
		return nil
	}
	now := m.Clock.Now().UTC()
	eventOpIDs := itemOperationIDs
	if len(eventOpIDs) == 0 || len(eventOpIDs) != len(items) {
		opID := operationID
		if opID == "" {
			opID = ids.NewHex()
		}
		eventOpIDs = slices.Repeat([]string{opID}, len(items))
	}
	type data struct {
		documentID *string
		tags       []any
	}
	events := make([]data, len(items))
	for i, it := range items {
		if d, ok := get(it, "document_id").(string); ok {
			events[i].documentID = &d
		}
		if l, ok := get(it, "tags").([]any); ok {
			events[i].tags = l
		}
	}
	store := pg.New(s.Engine.Names)
	return func(ctx context.Context, c *tx.Conn) error {
		for i, d := range events {
			m2 := pyjson.NewOrderedMap()
			if d.documentID != nil {
				m2.Set("document_id", *d.documentID)
			}
			if d.tags != nil {
				m2.Set("tags", d.tags)
			}
			if d.documentID != nil && *d.documentID != "" {
				n, err := store.CountDocumentMemories(ctx, c, bankID, *d.documentID)
				if err != nil {
					return err
				}
				m2.Set("memory_unit_count", n)
			}
			ev := outbox.NewEvent(outbox.EventRetainCompleted, bankID, eventOpIDs[i], "completed", now, m2)
			if err := m.FireEventWithConn(ctx, c, ev); err != nil {
				return err
			}
		}
		return nil
	}
}

// RetainOutboxFactory builds RetainOutbox callbacks that share one event operation id: the
// operation's, or one random id for the whole call. Nil without a webhook manager.
func (s *Service) RetainOutboxFactory(bankID, operationID string) func([]pipeline.Item) pipeline.OutboxFunc {
	return s.RetainOutboxFactoryItems(bankID, operationID, nil)
}

// RetainOutboxFactoryItems is RetainOutboxFactory for a folded execution: itemOperationIDs names
// the operation of each item, since its items came from several.
func (s *Service) RetainOutboxFactoryItems(bankID, operationID string, itemOperationIDs []string) func([]pipeline.Item) pipeline.OutboxFunc {
	if s.Webhooks == nil {
		return nil
	}
	opID := operationID
	if opID == "" {
		opID = ids.NewHex()
	}
	return func(items []pipeline.Item) pipeline.OutboxFunc {
		return s.retainOutbox(bankID, items, opID, itemOperationIDs)
	}
}

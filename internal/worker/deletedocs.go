package worker

import (
	"context"
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/documents"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func (x *Executor) deleteDocuments(ctx context.Context, t *Task, opID string) error {
	bankID := payloadString(t, "bank_id")
	if bankID == "" {
		return errors.New("bank_id is required for delete_documents task")
	}
	raw, _ := t.Payload.Get("selector")
	m, _ := raw.(*pyjson.OrderedMap)
	_, err := documents.New(x.Engine, x.Banks).DeleteMany(ctx, &engine.RequestContext{Internal: true}, bankID, selectorFromPayload(m), opID)
	return err
}

func selectorFromPayload(m *pyjson.OrderedMap) pg.DocumentSelector {
	sel := pg.DocumentSelector{TagsMatch: tags.AnyStrict}
	if m == nil {
		return sel
	}
	strs := func(key string) []string {
		v, _ := m.Get(key)
		l, ok := v.([]any)
		if !ok {
			return nil
		}
		out := make([]string, 0, len(l))
		for _, e := range l {
			s, _ := e.(string)
			out = append(out, s)
		}
		return out
	}
	sel.DocumentIDs, sel.Tags = strs("document_ids"), strs("tags")
	if v, ok := m.Get("id_prefix"); ok {
		if s, ok := v.(string); ok {
			sel.IDPrefix = &s
		}
	}
	if v, ok := m.Get("tags_match"); ok {
		if s, ok := v.(string); ok {
			sel.TagsMatch = tags.Match(s)
		}
	}
	if v, ok := m.Get("metadata"); ok {
		if md, ok := v.(*pyjson.OrderedMap); ok {
			sel.Metadata = map[string]string{}
			for k, e := range md.All() {
				s, _ := e.(string)
				sel.Metadata[k] = s
			}
		}
	}
	return sel
}

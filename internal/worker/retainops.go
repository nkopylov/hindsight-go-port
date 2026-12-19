package worker

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// itemOperationIDs is the queued operation behind each of n items: a fold's items come from its
// members, in member order; otherwise every item is opID's. Nil without either.
func itemOperationIDs(t *Task, opID string, n int) ([]string, bool, error) {
	if v, ok := t.Payload.Get("_fold_members"); ok && v != nil {
		refs, ok := v.([]any)
		if !ok {
			return nil, false, fmt.Errorf("_fold_members is a %T", v)
		}
		var ids []string
		for _, r := range refs {
			m, ok := r.(*pyjson.OrderedMap)
			if !ok {
				return nil, false, fmt.Errorf("a fold member is a %T", r)
			}
			id, _ := m.Get("operation_id")
			c, _ := m.Get("items_count")
			var count int
			switch x := c.(type) {
			case int:
				count = x
			case int64:
				count = int(x)
			default:
				return nil, false, fmt.Errorf("items_count of a fold member is a %T", c)
			}
			for range count {
				ids = append(ids, fmt.Sprint(id))
			}
		}
		if len(ids) > 0 {
			return ids, true, nil
		}
	}
	if opID == "" {
		return nil, false, nil
	}
	return slices.Repeat([]string{opID}, n), false, nil
}

// foldMemberIDs is the operation id of each member of a fold, primary first; nil without one.
func foldMemberIDs(t *Task) []string {
	v, _ := t.Payload.Get("_fold_members")
	refs, _ := v.([]any)
	var out []string
	for _, r := range refs {
		if m, ok := r.(*pyjson.OrderedMap); ok {
			id, _ := m.Get("operation_id")
			out = append(out, fmt.Sprint(id))
		}
	}
	return out
}

// submittedOperationIDs is the id each operation's caller was given, in the same order: an async
// retain answers with its parent while its children do the work, so a child maps to the
// parent_operation_id of its result_metadata; an operation without one keeps its own.
func (x *Executor) submittedOperationIDs(ctx context.Context, operationIDs []string) ([]string, error) {
	if len(operationIDs) == 0 {
		return nil, nil
	}
	var unique []string
	for _, id := range operationIDs {
		u, err := uuid.Parse(id)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(unique, u.String()) {
			unique = append(unique, u.String())
		}
	}
	c, err := x.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, "SELECT operation_id, result_metadata FROM "+
		x.Engine.Names.Table(ctx, "async_operations")+" WHERE operation_id = ANY($1)", unique)
	if err != nil {
		return nil, err
	}
	parents := map[string]string{}
	for rows.Next() {
		var id uuid.UUID
		var meta []byte
		if err := rows.Scan(&id, &meta); err != nil {
			rows.Close()
			return nil, err
		}
		if p := metadataString(meta, "parent_operation_id"); p != "" {
			parents[id.String()] = p
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, len(operationIDs))
	for i, id := range operationIDs {
		out[i] = id
		if p := parents[uuid.MustParse(id).String()]; p != "" {
			out[i] = p
		}
	}
	return out, nil
}

// metadataString is a string field of a result_metadata document; "" when absent or not a string.
func metadataString(meta []byte, key string) string {
	if len(meta) == 0 {
		return ""
	}
	v, err := pyjson.LoadsString(string(meta))
	if err != nil {
		return ""
	}
	m, _ := v.(*pyjson.OrderedMap)
	if m == nil {
		return ""
	}
	s, _ := m.Get(key)
	str, _ := s.(string)
	return str
}

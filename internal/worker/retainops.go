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
	rows, err := c.Query(ctx, "SELECT operation_id::text, result_metadata->>'parent_operation_id' FROM "+
		x.Engine.Names.Table(ctx, "async_operations")+" WHERE operation_id = ANY($1::uuid[])", unique)
	if err != nil {
		return nil, err
	}
	parents := map[string]string{}
	for rows.Next() {
		var id string
		var parent *string
		if err := rows.Scan(&id, &parent); err != nil {
			rows.Close()
			return nil, err
		}
		if parent != nil {
			parents[id] = *parent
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

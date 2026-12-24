package schema

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// State is what Startup would find in a schema.
type State struct {
	// Exists is false for a schema without Hindsight tables: Startup creates them.
	Exists   bool
	Revision string
	Head     string
	// Pending is how many migrations Startup would apply.
	Pending int
}

// Inspect reads the state of schema without changing it; a schema Startup would refuse is a *RevisionError.
func Inspect(ctx context.Context, tx pgx.Tx, schema string) (State, error) {
	ov, err := DefaultOverlay()
	if err != nil {
		return State{}, err
	}
	st := State{Head: ov.Head()}
	versions, exists, err := revision(ctx, tx.Conn(), schema)
	if err != nil || !exists {
		return st, err
	}
	st.Exists = true
	if len(versions) == 1 {
		if pending, ok := ov.Pending(versions[0]); ok {
			st.Revision, st.Pending = versions[0], len(pending)
			return st, nil
		}
	}
	return st, &RevisionError{Schema: schema, Versions: versions, Head: ov.Head()}
}

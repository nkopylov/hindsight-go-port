package operations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Sibling is one child of a batch parent as the rollup reads it; ResultMetadata is the jsonb text.
type Sibling struct {
	Status         string
	ErrorMessage   *string
	ResultMetadata string
}

// SummariseChildErrorMessages picks the failed parent's error: the most common non-empty stripped
// error of the failed children, the first seen on a tie.
func SummariseChildErrorMessages(siblings []Sibling) string {
	counts := map[string]int{}
	var order []string
	for _, s := range siblings {
		if s.Status != "failed" || s.ErrorMessage == nil {
			continue
		}
		msg := pyfmt.Strip(*s.ErrorMessage)
		if msg == "" {
			continue
		}
		if counts[msg] == 0 {
			order = append(order, msg)
		}
		counts[msg]++
	}
	if len(order) == 0 {
		return "One or more sub-batches failed"
	}
	best := order[0]
	for _, m := range order[1:] {
		if counts[m] > counts[best] {
			best = m
		}
	}
	return best
}

// parseMetadata is conn.parse_json(text) or {}: a jsonb text that is not a non-empty object is an
// error, as the reads that follow call .get on it.
func parseMetadata(text string) (*pyjson.OrderedMap, error) {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		v = text
	}
	if !pyval.Truthy(v) {
		return pyjson.NewOrderedMap(), nil
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, &pyval.Exception{Class: "AttributeError", Msg: fmt.Sprintf("'%s' object has no attribute 'get'", pyval.TypeName(v))}
	}
	return m, nil
}

// parentOf is the parent a child's result_metadata names; ok is false for a top-level operation.
func parentOf(md *pyjson.OrderedMap) (id string, parsed uuid.UUID, ok bool, err error) {
	v := get(md, "parent_operation_id")
	if !pyval.Truthy(v) {
		return "", uuid.UUID{}, false, nil
	}
	s, isStr := v.(string)
	if !isStr {
		return "", uuid.UUID{}, false, &pyval.Exception{Class: "AttributeError",
			Msg: fmt.Sprintf("'%s' object has no attribute 'replace'", pyval.TypeName(v))}
	}
	u, valid := ParseUUID(s)
	if !valid {
		return "", uuid.UUID{}, false, pyval.ValueError("badly formed hexadecimal UUID string")
	}
	return s, u, true, nil
}

// ParentUpdate is the write that finalizes a parent once every child is terminal.
type ParentUpdate struct {
	Status string
	// ErrorMessage is the failed parent's summary.
	ErrorMessage string
	// Outcome is the JSON merged into a completed parent's result_metadata.
	Outcome string
}

// DecideParent is the parent's final state from its children, or nil while any is pending or
// processing: any failure wins, then any cancellation, else completed with the summed outcome.
func DecideParent(siblings []Sibling) (*ParentUpdate, error) {
	if len(siblings) == 0 {
		return nil, nil
	}
	allCompleted, anyFailed, anyCancelled := true, false, false
	for _, s := range siblings {
		switch s.Status {
		case "completed":
		case "failed":
			anyFailed = true
		case "cancelled":
			anyCancelled = true
		default:
			return nil, nil
		}
		if s.Status != "completed" {
			allCompleted = false
		}
	}
	switch {
	case anyFailed:
		return &ParentUpdate{Status: "failed", ErrorMessage: SummariseChildErrorMessages(siblings)}, nil
	case anyCancelled:
		return &ParentUpdate{Status: "cancelled"}, nil
	case allCompleted:
		var agg RetainOutcomeAggregate
		for _, s := range siblings {
			md, err := parseMetadata(s.ResultMetadata)
			if err != nil {
				return nil, err
			}
			if err := agg.AddMetadata(md); err != nil {
				return nil, err
			}
		}
		out, err := pyjson.Dumps(agg.ToOutcomeMetadata().ToMap(), pyjson.Options{EnsureASCII: true})
		if err != nil {
			return nil, err
		}
		return &ParentUpdate{Status: "completed", Outcome: out}, nil
	}
	return nil, nil
}

// MaybeUpdateParent finalizes the parent of a child whose status the caller's transaction has
// just changed, once every sibling is terminal. The parent row is locked first; a cancelled
// parent is left alone. An error must roll the caller's transaction back.
func MaybeUpdateParent(ctx context.Context, names fq.Names, c *tx.Conn, childID uuid.UUID) error {
	err := maybeUpdateParent(ctx, names.Table(ctx, "async_operations"), c, childID)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to update parent operation for child %s: %v", childID, err))
	}
	return err
}

func maybeUpdateParent(ctx context.Context, table string, c *tx.Conn, childID uuid.UUID) error {
	var mdText, bankID string
	err := c.QueryRow(ctx, `
                SELECT result_metadata, bank_id
                FROM `+table+`
                WHERE operation_id = $1
                `, childID.String()).Scan(&mdText, &bankID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	md, err := parseMetadata(mdText)
	if err != nil {
		return err
	}
	parentID, parentUUID, ok, err := parentOf(md)
	if err != nil || !ok {
		return err
	}
	var locked string
	err = c.QueryRow(ctx, `
                SELECT operation_id
                FROM `+table+`
                WHERE operation_id = $1 AND bank_id = $2 AND status <> 'cancelled'
                FOR UPDATE
                `, parentUUID.String(), bankID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	filter, err := childFilter(parentID)
	if err != nil {
		return err
	}
	siblings, err := querySiblings(ctx, c, `
                SELECT status, error_message, result_metadata
                FROM `+table+`
                WHERE bank_id = $1
                AND result_metadata::jsonb @> $2::jsonb
                `, bankID, filter)
	if err != nil {
		return err
	}
	up, err := DecideParent(siblings)
	if err != nil || up == nil {
		return err
	}
	switch up.Status {
	case "failed":
		_, err = c.Exec(ctx, `
                    UPDATE `+table+`
                    SET status = $2, error_message = $3, updated_at = NOW(), completed_at = NOW()
                    WHERE operation_id = $1
                    `, parentUUID.String(), up.Status, up.ErrorMessage)
	case "cancelled":
		_, err = c.Exec(ctx, `
                    UPDATE `+table+`
                    SET status = $2, updated_at = NOW()
                    WHERE operation_id = $1
                    `, parentUUID.String(), up.Status)
	default:
		_, err = c.Exec(ctx, `
                    UPDATE `+table+`
                    SET status = $2,
                        result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $3::jsonb,
                        updated_at = NOW(),
                        completed_at = NOW()
                    WHERE operation_id = $1
                    `, parentUUID.String(), up.Status, up.Outcome)
	}
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, fmt.Sprintf("Updated parent operation %s to status '%s' (all children done)", parentID, up.Status))
	return nil
}

// childFilter is the containment filter that finds a parent's children by the id string they carry.
func childFilter(parentID string) (string, error) {
	m := pyjson.NewOrderedMap()
	m.Set("parent_operation_id", parentID)
	return pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
}

func querySiblings(ctx context.Context, c *tx.Conn, sql string, args ...any) ([]Sibling, error) {
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sibling
	for rows.Next() {
		var s Sibling
		if err := rows.Scan(&s.Status, &s.ErrorMessage, &s.ResultMetadata); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

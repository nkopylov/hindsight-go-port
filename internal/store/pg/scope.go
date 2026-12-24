package pg

import (
	"context"
	"fmt"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// DocumentInScope is whether the bank's document exists and its tags satisfy groups, always true without groups.
func (s *Store) DocumentInScope(ctx context.Context, c *tx.Conn, bankID, documentID string, groups []tags.Group) (bool, error) {
	if len(groups) == 0 {
		return true, nil
	}
	found, t, err := s.CurrentDocumentTags(ctx, c, bankID, documentID, false)
	return found && tags.SatisfyGroups(t, groups), err
}

// MemoryTags is the tags of the bank's memory, live or invalidated; found is false when there is none.
func (s *Store) MemoryTags(ctx context.Context, c *tx.Conn, bankID, unitID string) (found bool, t []string, err error) {
	live, err := s.GetMemories(ctx, c, bankID, []string{unitID})
	if err != nil {
		return false, nil, err
	}
	if len(live) > 0 {
		return true, live[0].Tags, nil
	}
	archived, err := s.GetArchivedMemory(ctx, c, bankID, unitID)
	if err != nil || archived == nil {
		return false, nil, err
	}
	return true, archived.Tags, nil
}

// MemoryInScope is DocumentInScope for a memory, live or invalidated.
func (s *Store) MemoryInScope(ctx context.Context, c *tx.Conn, bankID, unitID string, groups []tags.Group) (bool, error) {
	if len(groups) == 0 {
		return true, nil
	}
	found, t, err := s.MemoryTags(ctx, c, bankID, unitID)
	return found && tags.SatisfyGroups(t, groups), err
}

// CheckDocumentWrite refuses a write to a document the caller may not change: 404 when it is missing or outside the
// tags the caller reads, 403 when the caller only reads it. Without limits it reads nothing.
func (s *Store) CheckDocumentWrite(ctx context.Context, c *tx.Conn, scope engine.Scope, bankID, documentID string) error {
	if !scope.Limited() {
		return nil
	}
	found, t, err := s.CurrentDocumentTags(ctx, c, bankID, documentID, false)
	return checkWrite(scope, found, t, err, "Document", "document '"+documentID+"'")
}

// CheckMemoryWrite is CheckDocumentWrite for a memory, live or invalidated.
func (s *Store) CheckMemoryWrite(ctx context.Context, c *tx.Conn, scope engine.Scope, bankID, unitID string) error {
	if !scope.Limited() {
		return nil
	}
	found, t, err := s.MemoryTags(ctx, c, bankID, unitID)
	return checkWrite(scope, found, t, err, "Memory", "memory '"+unitID+"'")
}

func checkWrite(scope engine.Scope, found bool, t []string, err error, kind, what string) error {
	if err != nil {
		return err
	}
	if !found || !scope.Reads(t) {
		return &engine.ErrValidation{Status: 404, Reason: fmt.Sprintf("%s%s not found", kind, what[len(kind):])}
	}
	return scope.CheckWrite(t, what)
}

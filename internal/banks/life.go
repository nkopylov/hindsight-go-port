package banks

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
)

// BankDeletedError is a background job whose bank was deleted (or replaced) while it ran.
type BankDeletedError struct{ Msg string }

func (e *BankDeletedError) Error() string   { return e.Msg }
func (e *BankDeletedError) PyClass() string { return "BankDeletedError" }

type jobBank struct{ bankID, internalID string }

type jobBankKey struct{}

func (s *Service) internalID(ctx context.Context, c *tx.Conn, bankID string, lock bool) (string, error) {
	suffix := ""
	if lock {
		suffix = " FOR KEY SHARE"
	}
	var id uuid.UUID
	err := c.QueryRow(ctx, "SELECT internal_id FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1"+suffix, bankID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// BindJobBank binds the bank's current life (its internal_id) to the job running under the
// returned context; a bank that is already gone is a BankDeletedError.
func (s *Service) BindJobBank(ctx context.Context, bankID string) (context.Context, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return ctx, err
	}
	id, err := s.internalID(ctx, c.Conn, bankID, false)
	c.Release()
	if err != nil {
		return ctx, err
	}
	if id == "" {
		return ctx, &BankDeletedError{Msg: fmt.Sprintf("Bank '%s' no longer exists", bankID)}
	}
	return context.WithValue(ctx, jobBankKey{}, jobBank{bankID: bankID, internalID: id}), nil
}

// JobBankBound reports whether ctx runs a job bound to bankID, which must not create it.
func JobBankBound(ctx context.Context, bankID string) bool {
	b, ok := ctx.Value(jobBankKey{}).(jobBank)
	return ok && b.bankID == bankID
}

// AssertJobBankAlive fails with BankDeletedError when the job's bank was deleted since the job
// started; inside a transaction it also holds the bank row until commit. A no-op outside a job
// bound to bankID.
func (s *Service) AssertJobBankAlive(ctx context.Context, c *tx.Conn, bankID string) error {
	b, ok := ctx.Value(jobBankKey{}).(jobBank)
	if !ok || b.bankID != bankID {
		return nil
	}
	id, err := s.internalID(ctx, c, bankID, true)
	if err != nil {
		return err
	}
	if id != b.internalID {
		return &BankDeletedError{Msg: fmt.Sprintf("Bank '%s' was deleted while a background job was running for it", bankID)}
	}
	return nil
}

// AssertJobBankAliveOnPool is AssertJobBankAlive on a connection of its own.
func AssertJobBankAliveOnPool(ctx context.Context, e *engine.Engine, bankID string) error {
	return (&Service{e: e}).assertJobBankAliveOnPool(ctx, bankID)
}

func (s *Service) assertJobBankAliveOnPool(ctx context.Context, bankID string) error {
	if !JobBankBound(ctx, bankID) {
		return nil
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return s.AssertJobBankAlive(ctx, c.Conn, bankID)
}

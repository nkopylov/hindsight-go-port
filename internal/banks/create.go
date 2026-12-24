package banks

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
)

// IDMaxBytes bounds a caller-chosen id in UTF-8 bytes.
const IDMaxBytes = 192

// IDProblem is why a caller-chosen id that names a URL segment (bank, alias, mental model) cannot
// be created, or "" when it can; what names the id in the message.
func IDProblem(value, what string) string {
	if value == "" {
		return what + " must not be empty"
	}
	if len(value) > IDMaxBytes {
		return fmt.Sprintf("%s is too long: at most %d bytes of UTF-8 are allowed", what, IDMaxBytes)
	}
	for _, r := range value {
		if unicode.Is(unicode.Cc, r) {
			return what + " must not contain control characters"
		}
	}
	if strings.Contains(value, "/") {
		return what + " must not contain '/': it would split the URL path"
	}
	return ""
}

// ValidateNewBankID refuses (400) a bank id that must not be created; existing banks are never
// re-checked.
func ValidateNewBankID(bankID string) error {
	if p := IDProblem(bankID, "Bank id"); p != "" {
		return &engine.ErrValidation{Status: 400, Reason: p}
	}
	if strings.HasPrefix(bankID, "_") {
		return &engine.ErrValidation{Status: 400, Reason: "Bank id must not start with '_': that prefix is reserved"}
	}
	return nil
}

func knowledgeBankWrite(bankID string) error {
	return &engine.ErrValue{Msg: fmt.Sprintf("'%s' is a knowledge bank; write to it through /v1/default/knowledge-banks", bankID)}
}

// EnsureBankExists creates the bank row (and its vector indexes) when it is missing and reports
// whether this call created it. With c (an open transaction) the row commits with the caller's
// write: only WriteInBank passes one. Without, the bank is created in a transaction of its own
// and the default template applied here.
func (s *Service) EnsureBankExists(ctx context.Context, rc *engine.RequestContext, bankID string, c *tx.Conn) (bool, error) {
	if JobBankBound(ctx, bankID) {
		var err error
		if c != nil {
			err = s.AssertJobBankAlive(ctx, c, bankID)
		} else {
			err = s.assertJobBankAliveOnPool(ctx, bankID)
		}
		if err != nil {
			return false, err
		}
	}
	var kind *string
	var err error
	if c != nil {
		kind, err = s.kindOnConn(ctx, c, bankID)
	} else {
		kind, err = s.Kind(ctx, bankID)
	}
	if err != nil {
		return false, err
	}
	if kind != nil && *kind == "knowledge" {
		return false, knowledgeBankWrite(bankID)
	}
	if kind != nil {
		return false, nil
	}
	if err := ValidateNewBankID(bankID); err != nil {
		return false, err
	}
	if c != nil {
		return s.CreateBankRowOnConn(ctx, c, bankID)
	}
	var created bool
	err = pool.Retry(ctx, pool.DefaultMaxRetries, func(ctx context.Context) error {
		ac, err := s.acquire(ctx)
		if err != nil {
			return err
		}
		defer ac.Release()
		return ac.Transaction(ctx, func(ctx context.Context) error {
			created, err = s.CreateBankRowOnConn(ctx, ac.Conn, bankID)
			return err
		})
	})
	if err == nil && created {
		s.ApplyDefaultTemplate(ctx, rc, bankID)
	}
	return created, err
}

// WriteInBank runs write in one transaction that also creates the bank when it is missing,
// retried as a whole on a transient error. The default template is applied after the commit.
func (s *Service) WriteInBank(ctx context.Context, rc *engine.RequestContext, bankID string, write func(ctx context.Context, c *tx.Conn) error) error {
	var created bool
	err := s.e.Pool.RetryTx(ctx, func(ctx context.Context, c *tx.Conn) error {
		var err error
		if created, err = s.EnsureBankExists(ctx, rc, bankID, c); err != nil {
			return err
		}
		return write(ctx, c)
	})
	if err == nil && created {
		s.ApplyDefaultTemplate(ctx, rc, bankID)
	}
	return err
}

// ApplyDefaultTemplate applies the default bank template to a bank that was just created; a
// caller that created the bank on its own transaction calls it after the commit. Failures are
// logged by the hook, never returned.
func (s *Service) ApplyDefaultTemplate(ctx context.Context, rc *engine.RequestContext, bankID string) {
	if s.e.DefaultBankTemplate != nil {
		// The template is the server's own, so a limited key that creates the bank gets it whole.
		if _, scope, err := s.e.Scoped(ctx, rc); err == nil && scope.Limited() {
			own := *rc
			own.Internal = true
			rc = &own
		}
		s.e.DefaultBankTemplate(ctx, rc, bankID)
	}
}

// CreateBankRowOnConn inserts the default bank row unless it exists, refusing an id that is
// already an alias; a fresh row gets its per-bank vector indexes in the same transaction.
func (s *Service) CreateBankRowOnConn(ctx context.Context, c *tx.Conn, bankID string) (bool, error) {
	if err := s.RefuseAliasAsBankID(ctx, c, bankID); err != nil {
		return false, err
	}
	internalID := ids.NewUUID()
	var inserted *string
	rows, err := c.Query(ctx, `
        INSERT INTO `+s.e.Names.Table(ctx, "banks")+` (bank_id, name, disposition, mission, internal_id)
        VALUES ($1, $2, $3::jsonb, $4, $5)
        ON CONFLICT (bank_id) DO NOTHING
        RETURNING bank_id
        `, bankID, bankID, `{"skepticism": 3, "literalism": 3, "empathy": 3}`, "", internalID)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		inserted = &id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	if inserted == nil {
		return false, nil
	}
	if schema.PerBankIndexesEager(s.e.Config.Static.VectorIndexMinRows) {
		if err := schema.CreateBankVectorIndexes(ctx, c, s.e.Names.Schema(ctx), bankID, internalID.String()); err != nil {
			return false, err
		}
	}
	return true, nil
}

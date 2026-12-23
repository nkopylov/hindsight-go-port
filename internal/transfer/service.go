package transfer

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// Service exports, imports and clones banks.
type Service struct {
	Engine   *engine.Engine
	Banks    *banks.Service
	Pipeline *pipeline.Pipeline
	// Retain gives imported documents the webhooks and the maintenance of a retain.
	Retain *entry.Service
}

func (s *Service) with(ctx context.Context, fn func(c *pool.Conn) error) error {
	c, err := s.Engine.Pool.AcquireWithRetry(ctx, time.Duration(s.Engine.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return err
	}
	defer c.Release()
	return fn(c)
}

func (s *Service) exec(ctx context.Context, sql string, args ...any) error {
	return s.with(ctx, func(c *pool.Conn) error {
		_, err := c.Exec(ctx, sql, args...)
		return err
	})
}

// settings is the bank's resolved configuration as the write path reads it.
func (s *Service) settings(ctx context.Context, bankID string) (*pipeline.Settings, error) {
	res, err := s.Engine.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	labels, err := runtime.EntityLabels(res.Get("entity_labels"))
	if err != nil {
		return nil, err
	}
	storeText, _ := res.Get("store_document_text").(bool)
	return &pipeline.Settings{StoreDocumentText: storeText, SemanticThreshold: res.Static.SemanticLinkMinSimilarity, EntityLabels: labels}, nil
}

// spool gives fn a temporary file that is gone afterwards.
func spool(fn func(f *os.File) error) error {
	f, err := os.CreateTemp("", "hindsight-transfer-*.zip")
	if err != nil {
		return err
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	return fn(f)
}

// withStored runs fn on a local copy of a stored archive.
func (s *Service) withStored(ctx context.Context, key string, fn func(f *os.File, size int64) error) error {
	return spool(func(f *os.File) error {
		if err := s.Engine.Files.CopyTo(ctx, key, f); err != nil {
			return err
		}
		size, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}
		return fn(f, size)
	})
}

func (s *Service) recordResult(ctx context.Context, operationID string, result *pyjson.OrderedMap) error {
	if operationID == "" {
		return nil
	}
	return s.with(ctx, func(c *pool.Conn) error { return s.mergeResult(ctx, c.Conn, operationID, result) })
}

func (s *Service) mergeResult(ctx context.Context, c *tx.Conn, operationID string, result *pyjson.OrderedMap) error {
	text, err := pyjson.Dumps(result, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, "UPDATE "+s.Engine.Names.StoreTable(ctx, "async_operations")+
		" SET result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $1::jsonb WHERE operation_id = $2", text, operationID)
	return err
}

func (s *Service) discard(ctx context.Context, what, key string) {
	if err := s.Engine.Files.Delete(ctx, key); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to delete %s %s", what, key), "error", err)
	}
}

// bankCreated is run on the transaction that creates a restored bank's row.
type bankCreated func(ctx context.Context, c *tx.Conn, internalID string) error

// ImportBank restores an archive as a new bank: targetBankID, or the archive's own bank for "".
// With an operationID the operation is marked with the bank it created, so its retry replaces
// the half-restored bank instead of refusing it.
func (s *Service) ImportBank(ctx context.Context, r io.ReaderAt, size int64, targetBankID string, scope Scope, operationID string) (*BankResult, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	a, err := openArchive(r, size, bankEndpoint)
	if err != nil {
		return nil, err
	}
	m, err := a.bankManifest()
	if err != nil {
		return nil, err
	}
	bankID := targetBankID
	if bankID == "" {
		bankID = m.SourceBankID
	}
	var created bankCreated
	if operationID != "" {
		if err := s.dropPartialRestore(ctx, operationID, bankID); err != nil {
			return nil, err
		}
		created = func(ctx context.Context, c *tx.Conn, internalID string) error {
			return s.mergeResult(ctx, c, operationID, object("restored_bank_id", bankID, "restored_bank_internal_id", internalID))
		}
	}
	exists, err := s.bankExists(ctx, bankID)
	if err != nil {
		return nil, err
	}
	if !exists {
		if err := banks.ValidateNewBankID(bankID); err != nil {
			return nil, err
		}
	}
	return s.restoreBank(ctx, a, m, bankID, scope, created)
}

// dropPartialRestore deletes the bank an earlier attempt of the operation created and did not
// finish; the bank's internal id tells it from another one that took the name since.
func (s *Service) dropPartialRestore(ctx context.Context, operationID, bankID string) error {
	recs, err := s.queryRecords(ctx, "SELECT result_metadata FROM "+s.Engine.Names.StoreTable(ctx, "async_operations")+" WHERE operation_id = $1", operationID)
	if err != nil || len(recs) == 0 {
		return err
	}
	md, _ := pg.ParseJSON(recs[0].Get("result_metadata")).(*pyjson.OrderedMap)
	if md == nil {
		return nil
	}
	if id, _ := md.Get("restored_bank_id"); id != bankID {
		return nil
	}
	current, err := s.queryRecords(ctx, "SELECT internal_id::text AS internal_id FROM "+s.Engine.Names.StoreTable(ctx, "banks")+" WHERE bank_id = $1", bankID)
	if err != nil || len(current) == 0 {
		return err
	}
	if marked, _ := md.Get("restored_bank_internal_id"); marked != nil && marked != current[0].Get("internal_id") {
		return nil
	}
	slog.InfoContext(ctx, fmt.Sprintf("[transfer] Retrying operation %s: discarding partial restore of %s", operationID, bankID))
	_, err = s.Banks.DeleteBank(ctx, &engine.RequestContext{Internal: true}, bankID, true)
	return err
}

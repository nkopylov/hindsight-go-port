package transfer

import (
	"bytes"
	"context"
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

func (s *Service) submit(ctx context.Context, bankID, task string, payload *pyjson.OrderedMap) (string, error) {
	res, err := submit.Submit(ctx, s.Engine, submit.Request{BankID: bankID, OperationType: task, TaskType: task, TaskPayload: payload})
	if err != nil {
		return "", err
	}
	return res.OperationID, nil
}

func scopePayload(m *pyjson.OrderedMap, scope Scope) *pyjson.OrderedMap {
	m.Set("include_data", scope.Data)
	m.Set("include_bank_config", scope.BankConfig)
	m.Set("include_history", scope.History)
	return m
}

// badRequest turns the errors Python raises as ValueError into the caller's.
func badRequest(err error) error {
	var ve *pyerrors.ValidationError
	var de *pyjson.DecodeError
	if errors.As(err, &ve) || errors.As(err, &de) {
		return &engine.ErrValue{Msg: err.Error()}
	}
	return err
}

// SubmitExportDocuments queues an export of the bank's documents, all of them for no ids.
func (s *Service) SubmitExportDocuments(ctx context.Context, rc *engine.RequestContext, bankID string, docs []string, observations, knowledge bool) (string, error) {
	if (observations || knowledge) && len(docs) > 0 {
		return "", errWholeBankOnly()
	}
	ctx, err := s.Engine.BankWide(ctx, rc, "export documents", bankID, engine.NoHook)
	if err != nil {
		return "", err
	}
	var list any
	if len(docs) > 0 {
		l := make([]any, len(docs))
		for i, d := range docs {
			l[i] = d
		}
		list = l
	}
	return s.submit(ctx, bankID, "export_documents", object("document_ids", list, "include_observations", observations, "include_knowledge_base", knowledge))
}

// SubmitExportBank queues an export of the bank.
func (s *Service) SubmitExportBank(ctx context.Context, rc *engine.RequestContext, bankID string, scope Scope) (string, error) {
	ctx, err := s.Engine.BankWide(ctx, rc, "export the bank", bankID, engine.NoHook)
	if err != nil {
		return "", err
	}
	return s.submit(ctx, bankID, "export_bank", scopePayload(object(), scope))
}

// SubmitImportDocuments checks an uploaded archive, stores it and queues its import into the
// bank, which is created when it is missing.
func (s *Service) SubmitImportDocuments(ctx context.Context, rc *engine.RequestContext, bankID string, data []byte, onConflict string) (string, error) {
	ctx, err := s.Engine.BankWide(ctx, rc, "import documents", bankID, plugin.ImportDocuments)
	if err != nil {
		return "", err
	}
	a, err := openArchive(bytes.NewReader(data), int64(len(data)), documentEndpoint)
	if err != nil {
		return "", err
	}
	if _, err := a.manifest(); err != nil {
		return "", badRequest(err)
	}
	if err := s.askImport(ctx, rc, bankID, a); err != nil {
		return "", err
	}
	if _, err := s.Banks.EnsureBankExists(ctx, rc, bankID, nil); err != nil {
		return "", err
	}
	key := s.storageKey(ctx, bankID, "imports")
	if err := s.Engine.Files.PutStream(ctx, key, bytes.NewReader(data)); err != nil {
		return "", err
	}
	return s.submit(ctx, bankID, "import_documents", object("storage_key", key, "on_conflict", onConflict))
}

// refuseTarget refuses a restore into a bank that exists or under a name no bank can take.
func (s *Service) refuseTarget(ctx context.Context, rc *engine.RequestContext, target, what string) error {
	p, err := s.Banks.ProfileIfExists(ctx, target)
	if err != nil {
		return err
	}
	if p != nil {
		return &engine.ErrValue{Msg: "Target bank '" + target + "' already exists; a " + what + " writes into a fresh bank " +
			"(it is not a merge). Delete it first, or choose a different target bank id."}
	}
	if err := banks.ValidateNewBankID(target); err != nil {
		return err
	}
	if err := s.with(ctx, func(c *pool.Conn) error { return s.Banks.RefuseAliasAsBankID(ctx, c.Conn, target) }); err != nil {
		return err
	}
	return s.Engine.AskCreateBank(ctx, rc, target)
}

// askImport checks that the archive's documents parse and asks the operation validator about them.
func (s *Service) askImport(ctx context.Context, rc *engine.RequestContext, bankID string, a *archive) error {
	ask := &plugin.ImportRequest{By: engine.Actor(ctx, rc), Bank: bankID}
	for d, err := range a.documents() {
		if err != nil {
			return badRequest(err)
		}
		if s.Engine.Validator != nil {
			ask.Documents = append(ask.Documents, plugin.ImportDocument{ID: d.ID, Content: deref(d.OriginalText)})
		}
	}
	return s.Engine.Ask(ctx, "import", func(v plugin.OperationValidator) error { return v.ValidateImport(ctx, ask) })
}

// SubmitImportBank stores an uploaded bank archive and queues its restore as a new bank: target,
// or the archive's own bank for "". The operation belongs to bankID, which must exist.
func (s *Service) SubmitImportBank(ctx context.Context, rc *engine.RequestContext, bankID string, data []byte, target string, scope Scope) (string, error) {
	if err := scope.check(); err != nil {
		return "", err
	}
	ctx, err := s.Engine.BankWide(ctx, rc, "import into the bank", bankID, engine.NoHook)
	if err != nil {
		return "", err
	}
	if target == "" {
		a, err := openArchive(bytes.NewReader(data), int64(len(data)), bankEndpoint)
		if err != nil {
			return "", err
		}
		m, err := a.bankManifest()
		if err != nil {
			return "", badRequest(err)
		}
		target = m.SourceBankID
	}
	if err := s.refuseTarget(ctx, rc, target, "bank restore"); err != nil {
		return "", err
	}
	if scope.Data && s.Engine.Validator != nil {
		a, err := openArchive(bytes.NewReader(data), int64(len(data)), bankEndpoint)
		if err != nil {
			return "", err
		}
		if err := s.askImport(ctx, rc, target, a); err != nil {
			return "", err
		}
	}
	key := s.storageKey(ctx, bankID, "imports")
	if err := s.Engine.Files.PutStream(ctx, key, bytes.NewReader(data)); err != nil {
		return "", err
	}
	return s.submit(ctx, bankID, "import_bank", scopePayload(object("storage_key", key, "target_bank_id", target), scope))
}

// SubmitCloneBank queues a copy of the bank as the new bank target.
func (s *Service) SubmitCloneBank(ctx context.Context, rc *engine.RequestContext, bankID, target string, scope Scope) (string, error) {
	if target == bankID {
		return "", &engine.ErrValue{Msg: "A bank cannot be cloned onto itself; choose a different target_bank_id"}
	}
	if err := banks.ValidateNewBankID(target); err != nil {
		return "", err
	}
	ctx, err := s.Engine.BankWide(ctx, rc, "clone the bank", bankID, engine.NoHook)
	if err != nil {
		return "", err
	}
	if err := s.refuseTarget(ctx, rc, target, "clone"); err != nil {
		return "", err
	}
	return s.submit(ctx, bankID, "clone_bank", scopePayload(object("target_bank_id", target), scope))
}

package transfer

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

var internalCaller = &engine.RequestContext{Internal: true}

// payload reads a task's payload.
type payload struct{ *pyjson.OrderedMap }

func (p payload) str(k string) string { v, _ := p.Get(k); s, _ := v.(string); return s }

func (p payload) flag(k string, def bool) bool {
	v, ok := p.Get(k)
	if !ok {
		return def
	}
	return pyval.Truthy(v)
}

func (p payload) scope() (Scope, error) {
	s := Scope{Data: p.flag("include_data", true), BankConfig: p.flag("include_bank_config", true), History: p.flag("include_history", false)}
	return s, s.check()
}

func missingPayload(what string) error { return &engine.ErrValue{Msg: what + " task"} }

func (s *Service) storageKey(ctx context.Context, bankID, dir string) string {
	return banks.StoragePrefix(s.Engine.Names.Schema(ctx), bankID) + dir + "/" + ids.NewUUID().String() + "/transfer.zip"
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// storeExport stores what export writes, as it is written, and records on the operation where
// to download it.
func (s *Service) storeExport(ctx context.Context, bankID, operationID, filename string, export func(ctx context.Context, w io.Writer) error) error {
	key := s.storageKey(ctx, bankID, "exports")
	pr, pw := io.Pipe()
	stored := make(chan error, 1)
	go func() {
		err := s.Engine.Files.PutStream(ctx, key, pr)
		_ = pr.CloseWithError(err)
		stored <- err
	}()
	out := &countingWriter{w: pw}
	_ = pw.CloseWithError(export(ctx, out))
	if err := <-stored; err != nil {
		return err
	}
	url, err := s.Engine.Files.DownloadURL(ctx, key)
	if err != nil {
		return err
	}
	return s.recordResult(ctx, operationID, object("storage_key", key, "download_url", url, "byte_size", out.n, "filename", filename))
}

// RunExportDocuments runs an export_documents task.
func (s *Service) RunExportDocuments(ctx context.Context, task *pyjson.OrderedMap, operationID string) error {
	p := payload{task}
	bankID := p.str("bank_id")
	if bankID == "" {
		return missingPayload("bank_id is required for export_documents")
	}
	var docs []string
	if v, _ := p.Get("document_ids"); v != nil {
		l, _ := v.([]any)
		docs = make([]string, len(l))
		for i, d := range l {
			docs[i], _ = d.(string)
		}
	}
	return s.storeExport(ctx, bankID, operationID, bankID+"-documents.zip", func(ctx context.Context, w io.Writer) error {
		return s.ExportDocuments(ctx, w, bankID, docs, p.flag("include_observations", false), p.flag("include_knowledge_base", false))
	})
}

// RunExportBank runs an export_bank task.
func (s *Service) RunExportBank(ctx context.Context, task *pyjson.OrderedMap, operationID string) error {
	p := payload{task}
	bankID := p.str("bank_id")
	if bankID == "" {
		return missingPayload("bank_id is required for export_bank")
	}
	scope, err := p.scope()
	if err != nil {
		return err
	}
	return s.storeExport(ctx, bankID, operationID, bankID+"-bank.zip", func(ctx context.Context, w io.Writer) error {
		return s.ExportBank(ctx, w, bankID, scope)
	})
}

// RunImportDocuments runs an import_documents task and deletes the uploaded archive.
func (s *Service) RunImportDocuments(ctx context.Context, task *pyjson.OrderedMap, operationID string) error {
	p := payload{task}
	bankID, key, onConflict := p.str("bank_id"), p.str("storage_key"), p.str("on_conflict")
	if bankID == "" || key == "" {
		return missingPayload("bank_id and storage_key are required for import_documents")
	}
	if onConflict == "" {
		onConflict = "skip"
	}
	var res *documentsResult
	if err := s.withStored(ctx, key, func(f *os.File, size int64) error {
		if _, err := s.Banks.EnsureBankExists(ctx, internalCaller, bankID, nil); err != nil {
			return err
		}
		a, err := openArchive(f, size, documentEndpoint)
		if err != nil {
			return err
		}
		if res, err = s.importDocuments(ctx, a, bankID, onConflict, s.Retain.RetainOutboxFactory(bankID, "")); err != nil {
			return err
		}
		s.tellImported(ctx, bankID, a, res.units, res.RemappedIDs)
		return nil
	}); err != nil {
		return err
	}
	if err := s.Retain.SubmitPostInsertMaintenance(ctx, bankID, internalCaller); err != nil {
		return err
	}
	skipped := make([]any, len(res.SkippedIDs))
	for i, id := range res.SkippedIDs {
		skipped[i] = id
	}
	if err := s.recordResult(ctx, operationID, object("documents_imported", res.Documents, "documents_skipped", res.Skipped,
		"facts_imported", res.Facts, "observations_imported", res.Observations, "observations_skipped", res.ObservationsSkipped,
		"mental_models_imported", res.MentalModels, "knowledge_pages_imported", res.Pages, "skipped_document_ids", skipped,
		"remapped_document_ids", res.RemappedIDs)); err != nil {
		return err
	}
	s.discard(ctx, "import archive", key)
	return nil
}

// tellImported tells the operation validator about each document an import wrote, reading its text from the archive again.
func (s *Service) tellImported(ctx context.Context, bankID string, a *archive, units map[string][]string, remapped *pyjson.OrderedMap) {
	if s.Engine.Validator == nil {
		return
	}
	for d, err := range a.documents() {
		if err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("The operation validator was not told about every document imported into bank %s: %v", bankID, err))
			return
		}
		ids, ok := units[d.ID]
		if !ok {
			continue
		}
		ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == "" })
		id := d.ID
		if v, _ := remapped.Get(d.ID); v != nil {
			id, _ = v.(string)
		}
		s.Engine.Tell(ctx, "retain", func(v plugin.OperationValidator) error {
			return v.OnRetainComplete(ctx, &plugin.RetainResult{By: engine.Actor(ctx, internalCaller), Bank: bankID,
				Items: []plugin.RetainItem{{Content: deref(d.OriginalText)}}, Document: id, MemoryIDs: [][]string{ids},
				Source: plugin.FromImport, ProcessedContentTokens: new(int)})
		})
	}
}

// RunImportBank runs an import_bank task and deletes the uploaded archive.
func (s *Service) RunImportBank(ctx context.Context, task *pyjson.OrderedMap, operationID string) error {
	p := payload{task}
	key, target := p.str("storage_key"), p.str("target_bank_id")
	if key == "" || target == "" {
		return missingPayload("storage_key and target_bank_id are required for import_bank")
	}
	scope, err := p.scope()
	if err != nil {
		return err
	}
	var res *BankResult
	if err := s.withStored(ctx, key, func(f *os.File, size int64) error {
		if res, err = s.ImportBank(ctx, f, size, target, scope, operationID); err != nil {
			return err
		}
		a, err := openArchive(f, size, bankEndpoint)
		if err != nil {
			return err
		}
		s.tellImported(ctx, res.BankID, a, res.units, pyjson.NewOrderedMap())
		return nil
	}); err != nil {
		return err
	}
	if err := s.recordResult(ctx, operationID, res.metadata()); err != nil {
		return err
	}
	s.discard(ctx, "bank import archive", key)
	return nil
}

// RunCloneBank runs a clone_bank task: an export and a restore through a temporary file.
func (s *Service) RunCloneBank(ctx context.Context, task *pyjson.OrderedMap, operationID string) error {
	p := payload{task}
	source, target := p.str("bank_id"), p.str("target_bank_id")
	if source == "" || target == "" {
		return missingPayload("bank_id and target_bank_id are required for clone_bank")
	}
	scope, err := p.scope()
	if err != nil {
		return err
	}
	return spool(func(f *os.File) error {
		out := &countingWriter{w: f}
		if err := s.ExportBank(ctx, out, source, scope); err != nil {
			return err
		}
		res, err := s.ImportBank(ctx, f, out.n, target, scope, operationID)
		if err != nil {
			return err
		}
		md := res.metadata()
		md.Set("archive_byte_size", out.n)
		return s.recordResult(ctx, operationID, md)
	})
}

package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/parsers"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func init() { registrars = append(registrars, (*Server).registerFiles) }

func (s *Server) registerFiles() error {
	p, err := parsers.New(&s.d.Config.Static)
	if err != nil {
		return err
	}
	s.parsers = p
	return s.Handle(http.MethodPost, "/v1/default/banks/{bank_id}/files/retain", s.retainFiles)
}

// Parsers are the file parsers this server has the settings for.
func (s *Server) Parsers() *parsers.Registry { return s.parsers }

// upload is one file with the metadata of its operation.
type upload struct {
	file *binding.Upload
	doc  string
	// task is what the conversion task carries besides the file itself.
	task *pyjson.OrderedMap
}

func (s *Server) retainFiles(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	uploads, err := s.fileUploads(b)
	var opIDs []string
	if err == nil {
		opIDs, err = s.submitFiles(r, bankID, uploads)
	}
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/files/retain")
		return
	}
	writeModel(w, apiresp.FileRetainResponse{OperationIDs: opIDs})
}

// fileUploads checks the request and pairs each file with its metadata.
func (s *Server) fileUploads(b *binding.Bound) ([]upload, error) {
	st := &s.d.Config.Static
	refuse := func(format string, args ...any) error {
		return errmap.New(http.StatusBadRequest, fmt.Sprintf(format, args...))
	}
	if !st.EnableFileUploadAPI {
		return nil, errmap.New(http.StatusNotFound, "File upload API is disabled. Set HINDSIGHT_API_ENABLE_FILE_UPLOAD_API=true to enable.")
	}
	text, _ := b.Values["request"].(string)
	req, err := fileRetainRequest(text)
	if err != nil {
		return nil, refuse("Invalid request JSON: %v", err)
	}
	files, _ := b.Values["files"].([]any)
	if len(files) > st.FileConversionMaxBatchSize {
		return nil, refuse("Too many files. Maximum %d files per request.", st.FileConversionMaxBatchSize)
	}
	metas, _ := fileField(req, "files_metadata").([]any)
	if len(metas) > 0 && len(metas) != len(files) {
		return nil, refuse("files_metadata count (%d) must match files count (%d)", len(metas), len(files))
	}
	allowed := s.parsers.Names()
	if st.FileParserAllowlist != nil {
		allowed = *st.FileParserAllowlist
	}
	chain := func(raw any, where string) ([]any, error) {
		var names []any
		switch x := raw.(type) {
		case string:
			names = []any{x}
		case []any:
			names = x
		default:
			names = anyStrings(st.FileParser)
		}
		var refused []any
		for _, n := range names {
			if name, _ := n.(string); !slices.Contains(allowed, name) {
				refused = append(refused, n)
			}
		}
		if len(refused) > 0 {
			return nil, refuse("Parser(s) not available (%s): %s. Available: %s", where, pyval.Repr(refused), pyval.ReprStrings(allowed))
		}
		return names, nil
	}
	if p := fileField(req, "parser"); p != nil {
		if _, err := chain(p, "request-level parser"); err != nil {
			return nil, err
		}
	}
	out := make([]upload, len(files))
	total := 0
	for i, f := range files {
		file, ok := f.(*binding.Upload)
		if !ok {
			return nil, fmt.Errorf("a file of the form is a %T", f)
		}
		total += len(file.Data)
		meta := &binding.Model{Fields: pyjson.NewOrderedMap()}
		if len(metas) > 0 {
			meta, _ = metas[i].(*binding.Model)
		}
		raw := fileField(meta, "parser")
		if raw == nil {
			raw = fileField(req, "parser")
		}
		names, err := chain(raw, "file '"+file.Filename+"'")
		if err != nil {
			return nil, err
		}
		doc, _ := fileField(meta, "document_id").(string)
		if doc == "" {
			doc = "file_" + ids.NewUUID().String()
		}
		metadata, _ := fileField(meta, "metadata").(*pyjson.OrderedMap)
		if metadata == nil {
			metadata = pyjson.NewOrderedMap()
		}
		tags, _ := fileField(meta, "tags").([]any)
		if tags == nil {
			tags = []any{}
		}
		contentType := file.ContentType
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		task := pyjson.NewOrderedMap()
		task.Set("document_id", doc)
		task.Set("storage_key", nil)
		task.Set("original_filename", file.Filename)
		task.Set("content_type", contentType)
		task.Set("parser", names)
		task.Set("context", fileField(meta, "context"))
		task.Set("metadata", metadata)
		task.Set("tags", tags)
		task.Set("document_tags", []any{})
		task.Set("timestamp", fileField(meta, "timestamp"))
		if st, _ := fileField(meta, "strategy").(string); st != "" {
			task.Set("strategy", st)
		}
		out[i] = upload{file: file, doc: doc, task: task}
	}
	if maxMB := st.FileConversionMaxBatchSizeMb; total > maxMB<<20 {
		return nil, refuse("Total batch size (%.1fMB) exceeds maximum of %dMB", float64(total)/(1<<20), maxMB)
	}
	return out, nil
}

// submitFiles stores every file and queues its conversion.
func (s *Server) submitFiles(r *http.Request, bankID string, uploads []upload) ([]string, error) {
	e := s.d.Engine
	rc := RequestContext(r)
	ctx, _, err := e.Scoped(r.Context(), rc, bankID, engine.NoHook)
	if err != nil {
		return nil, err
	}
	items := make([]pipeline.Item, len(uploads))
	for i, u := range uploads {
		items[i] = u.task
	}
	if err := s.retain.svc.CheckWrites(ctx, rc, bankID, items, nil, ""); err != nil {
		return nil, err
	}
	opIDs := make([]string, len(uploads))
	for i, u := range uploads {
		if opIDs[i], err = s.submitFile(ctx, bankID, u); err != nil {
			return nil, err
		}
	}
	return opIDs, nil
}

func (s *Server) submitFile(ctx context.Context, bankID string, u upload) (string, error) {
	e := s.d.Engine
	key := banks.StoragePrefix(e.Names.Schema(ctx), bankID) + "files/" + ids.NewUUID().String() + "/" + u.file.Filename
	if err := e.Files.Put(ctx, key, u.file.Data); err != nil {
		return "", err
	}
	u.task.Set("storage_key", key)
	md := pyjson.NewOrderedMap()
	md.Set("original_filename", u.file.Filename)
	md.Set("document_id", u.doc)
	res, err := submit.Submit(ctx, e, submit.Request{BankID: bankID, OperationType: "file_convert_retain",
		TaskType: "file_convert_retain", TaskPayload: u.task, ResultMetadata: md})
	if err != nil {
		return "", err
	}
	return res.OperationID, nil
}

// jsonMessages are pydantic's messages where validation of JSON text words them its own way.
var jsonMessages = map[string]string{
	"model_type": "Input should be an object",
	"dict_type":  "Input should be an object",
	"list_type":  "Input should be a valid array",
}

// fileRetainRequest is FileRetainRequest.model_validate_json(text); its error reads as pydantic's.
func fileRetainRequest(text string) (*binding.Model, error) {
	refusal := func(errs ...pyerrors.LineError) error {
		return &pyerrors.ValidationError{Title: "FileRetainRequest", Errors: errs}
	}
	if msg := pyjson.JiterError(text); msg != "" {
		return nil, refusal(pyerrors.LineError{Type: "json_invalid", Msg: "Invalid JSON: " + msg, Input: text})
	}
	in, err := pyjson.LoadsString(text)
	if err != nil {
		return nil, err
	}
	out, err := binding.Validate(binding.Definition(binding.FileRetainRequest), in)
	var ve *binding.ValidationError
	if errors.As(err, &ve) {
		lines := make([]pyerrors.LineError, len(ve.Errors))
		for i, d := range ve.Errors {
			msg := d.Msg
			if m := jsonMessages[d.Type]; m != "" {
				msg = m
			}
			lines[i] = pyerrors.LineError{Loc: d.Loc, Type: d.Type, Msg: msg, Input: pyval.ToFmt(d.Input)}
		}
		return nil, refusal(lines...)
	}
	if err != nil {
		return nil, err
	}
	m, ok := out.(*binding.Model)
	if !ok {
		return nil, fmt.Errorf("the request validated to %T", out)
	}
	return m, nil
}

func fileField(m *binding.Model, name string) any {
	v, _ := m.Fields.Get(name)
	return v
}

func anyStrings(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

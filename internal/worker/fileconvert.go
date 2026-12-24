package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// fileConvertRetain converts an uploaded file to Markdown, then queues the retain of the text and
// completes this operation in one transaction, so no slot is held while facts are extracted.
func (x *Executor) fileConvertRetain(ctx context.Context, t *Task, opID string) error {
	bankID, key, doc := payloadString(t, "bank_id"), payloadString(t, "storage_key"), payloadString(t, "document_id")
	if bankID == "" || key == "" || doc == "" {
		return pyval.ValueError("bank_id, storage_key, and document_id are required for file_convert_retain task")
	}
	filename := payloadString(t, "original_filename")
	slog.InfoContext(ctx, fmt.Sprintf("[FILE_CONVERT_RETAIN] Starting for bank_id=%s, document_id=%s, file=%s", bankID, doc, filename))
	text, parser, err := x.convertFile(ctx, t, key, filename)
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		return &pyerrors.Error{Class: "RuntimeError", Msg: fmt.Sprintf("Failed to parse file '%s': %s", filename, pyerrors.Str(err)), Cause: err}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[FILE_CONVERT_RETAIN] Converted file for bank_id=%s, document_id=%s, %d chars. Submitting retain task.",
		bankID, doc, utf8.RuneCountInString(text)))
	x.Engine.Tell(ctx, "file_convert", func(v plugin.OperationValidator) error {
		return v.OnFileConvertComplete(ctx, &plugin.FileConvertResult{By: engine.Actor(ctx, &engine.RequestContext{Internal: true}), Bank: bankID, Parser: parser, Filename: filename, Text: text})
	})

	retainID := ids.NewUUID().String()
	payload, err := retainPayload(t, retainID, bankID, doc, key, text)
	if err != nil {
		return err
	}
	md := pyjson.NewOrderedMap()
	md.Set("document_id", doc)
	md.Set("original_filename", filename)
	mdText, err := pyjson.Dumps(md, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	if err := x.handOver(ctx, opID, retainID, bankID, doc, mdText, payload); err != nil {
		return err
	}
	slog.InfoContext(ctx, fmt.Sprintf("[FILE_CONVERT_RETAIN] Completed conversion for bank_id=%s, document_id=%s. Retain task submitted as operation %s", bankID, doc, retainID))
	if x.Engine.Config.Static.FileDeleteAfterRetain {
		if err := x.Engine.Files.Delete(ctx, key); err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("[FILE_CONVERT_RETAIN] Failed to delete file %s: %v", key, err))
		}
	}
	return nil
}

func (x *Executor) convertFile(ctx context.Context, t *Task, key, filename string) (text, parser string, err error) {
	data, err := x.Engine.Files.Get(ctx, key)
	if err != nil {
		return "", "", err
	}
	v, _ := t.Payload.Get("parser")
	list, _ := v.([]any)
	var chain []string
	for _, p := range list {
		name, _ := p.(string)
		chain = append(chain, name)
	}
	if len(chain) == 0 {
		return "", "", pyval.ValueError("No parser chain defined for file_convert_retain task")
	}
	text, parser, err = x.Parsers.Convert(ctx, chain, data, filename)
	return llm.SanitizeText(text), parser, err
}

// retainPayload is the task_payload of the retain that stores the converted text.
func retainPayload(t *Task, retainID, bankID, doc, key, text string) (string, error) {
	get := func(k string, def any) any {
		if v, ok := t.Payload.Get(k); ok {
			return v
		}
		return def
	}
	item := pyjson.NewOrderedMap()
	item.Set("content", text)
	item.Set("document_id", doc)
	item.Set("context", get("context", nil))
	item.Set("metadata", get("metadata", pyjson.NewOrderedMap()))
	item.Set("tags", get("tags", []any{}))
	switch ts := get("timestamp", nil); {
	case ts == "unset":
		item.Set("event_date", nil)
	case pyval.Truthy(ts):
		item.Set("event_date", ts)
	}
	full := pyjson.NewOrderedMap()
	full.Set("type", "batch_retain")
	full.Set("operation_id", retainID)
	full.Set("bank_id", bankID)
	full.Set("contents", []any{llm.SanitizeValue(item)})
	if tags := llm.SanitizeValue(get("document_tags", nil)); pyval.Truthy(tags) {
		full.Set("document_tags", tags)
	}
	for _, k := range []string{"strategy", "_tenant_id", "_api_key_id"} {
		if v := get(k, nil); pyval.Truthy(v) {
			full.Set(k, v)
		}
	}
	file := pyjson.NewOrderedMap()
	file.Set("file_storage_key", key)
	file.Set("file_original_name", get("original_filename", nil))
	file.Set("file_content_type", get("content_type", nil))
	full.Set("_file_metadata", file)
	return pyjson.Dumps(full, pyjson.Options{EnsureASCII: true})
}

func (x *Executor) handOver(ctx context.Context, opID, retainID, bankID, doc, metadata, payload string) error {
	c, err := x.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	table := x.Engine.Names.Table(ctx, "async_operations")
	return c.Transaction(ctx, func(ctx context.Context) error {
		if _, err := c.Exec(ctx, "INSERT INTO "+table+
			" (operation_id, bank_id, operation_type, result_metadata, status, task_payload, serialization_key)"+
			" VALUES ($1, $2, 'retain', $3, 'pending', $4::jsonb, $5)", retainID, bankID, metadata, payload, doc); err != nil {
			return err
		}
		if opID == "" {
			return nil
		}
		id, err := uuid.Parse(opID)
		if err != nil {
			return err
		}
		_, err = c.Exec(ctx, "UPDATE "+table+
			" SET status = 'completed', error_message = NULL, updated_at = NOW(), completed_at = NOW() WHERE operation_id = $1", id.String())
		return err
	})
}

// recordUploadedFile puts the reference to the uploaded file on the document a converted file's
// retain has just written.
func (x *Executor) recordUploadedFile(ctx context.Context, t *Task, bankID string, items []pipeline.Item) error {
	v, _ := t.Payload.Get("_file_metadata")
	file, _ := v.(*pyjson.OrderedMap)
	if file == nil || file.Len() == 0 || len(items) != 1 {
		return nil
	}
	d, _ := items[0].Get("document_id")
	doc, _ := d.(string)
	if doc == "" {
		return nil
	}
	key, _ := file.Get("file_storage_key")
	name, _ := file.Get("file_original_name")
	contentType, _ := file.Get("file_content_type")
	c, err := x.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	var id string
	err = c.QueryRow(ctx, "UPDATE "+x.Engine.Names.StoreTable(ctx, "documents")+
		" SET file_storage_key = $3, file_original_name = $4, file_content_type = $5, updated_at = NOW()"+
		" WHERE id = $1 AND bank_id = $2 RETURNING id", doc, bankID, key, name, contentType).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		slog.WarnContext(ctx, fmt.Sprintf("[BATCH_RETAIN_TASK] No document %s in bank %s to record its uploaded file on", doc, bankID))
		return nil
	}
	return err
}

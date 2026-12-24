package entry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/split"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

// RetainOperationConflictError is a caller-chosen operation_id that already names another bank's
// operation or another operation type; the API answers 409.
type RetainOperationConflictError struct{ Msg string }

func (e *RetainOperationConflictError) Error() string   { return e.Msg }
func (e *RetainOperationConflictError) PyClass() string { return "RetainOperationConflictError" }

// AsyncRequest is one queued retain: the items of one strategy group.
type AsyncRequest struct {
	BankID string
	Items  []pipeline.Item
	RC     *engine.RequestContext
	// DocumentTags nil means none were given.
	DocumentTags []string
	Strategy     *string
	// OperationID is the caller's normalized UUID, or "".
	OperationID string
	// Ingress are the attachments just stored for each document: a refused retain takes them back.
	Ingress map[string][]string
}

// AsyncResult is the parent operation and how many items it covers.
type AsyncResult struct {
	OperationID string
	ItemsCount  int
}

// SubmitAsyncRetain queues the items: a parent batch_retain operation and one retain child per
// token-budget sub-batch, in one transaction. A caller-chosen operation_id that this bank already
// used for a batch_retain returns that operation and queues nothing.
func (s *Service) SubmitAsyncRetain(ctx context.Context, req AsyncRequest) (*AsyncResult, error) {
	e := s.Engine
	ctx, _, err := e.Scoped(ctx, req.RC, "", engine.NoBank)
	if err != nil {
		return nil, err
	}
	items := make([]pipeline.Item, len(req.Items))
	for i, it := range req.Items {
		items[i], _ = llm.SanitizeValue(it).(*pyjson.OrderedMap)
	}
	var docTags []string
	if req.DocumentTags != nil {
		docTags = make([]string, len(req.DocumentTags))
		for i, t := range req.DocumentTags {
			docTags[i] = llm.SanitizeText(t)
		}
	}
	var strategy string
	if req.Strategy != nil {
		strategy = llm.SanitizeText(*req.Strategy)
	}
	if items, err = s.admit(ctx, Request{BankID: req.BankID, Items: items, RC: req.RC, DocumentTags: docTags, Strategy: strategy}, req.Ingress); err != nil {
		return nil, err
	}
	if err := s.ValidateRetainUpdateModes(ctx, req.BankID, items); err != nil {
		return nil, err
	}
	if req.OperationID != "" {
		replay, err := s.resolveRetainReplay(ctx, req.OperationID, req.BankID)
		if err != nil || replay != nil {
			return replay, err
		}
	}
	var docIDs []string
	count := map[string]int{}
	for _, it := range items {
		if d := get(it, "document_id"); pyval.Truthy(d) {
			ds, _ := d.(string)
			docIDs = append(docIDs, ds)
			count[ds]++
		}
	}
	var dups []string
	for _, d := range docIDs {
		if count[d] > 1 {
			dups = append(dups, pyval.Repr(d))
			count[d] = 0
		}
	}
	if len(dups) > 0 {
		return nil, &engine.ErrValue{Msg: fmt.Sprintf("Batch contains duplicate document_ids: [%s]. Each content item in an "+
			"async batch must have a unique document_id to avoid races between the parallel "+
			"workers that process them. To fold several items into one document, send the "+
			"batch synchronously (async=false), which processes them sequentially.", strings.Join(dups, ", "))}
	}

	totalTokens := s.countTokens(items)
	subBatches := split.SplitContentsIntoAsyncChildren(items, e.Config.Static.RetainBatchTokens, s.Tokens.Count)
	if n := len(subBatches); n > 1 {
		sizes := make([]int, n)
		lo, hi, sum := len(subBatches[0]), len(subBatches[0]), 0
		for i, b := range subBatches {
			sizes[i] = len(b)
			lo, hi, sum = min(lo, len(b)), max(hi, len(b)), sum+len(b)
		}
		if n <= 20 {
			slog.InfoContext(ctx, fmt.Sprintf("Large async retain batch (%s tokens from %d items). Split into %d child operations: %s items each",
				thousands(totalTokens), len(items), n, pyIntList(sizes)))
		} else {
			slog.InfoContext(ctx, fmt.Sprintf("Large async retain batch (%s tokens from %d items). Split into %d child operations "+
				"(items per child: min=%d, max=%d, total=%d)", thousands(totalTokens), len(items), n, lo, hi, sum))
		}
	}

	parentID := req.OperationID
	if parentID == "" {
		parentID = ids.NewUUID().String()
	}
	parentMeta := pyjson.NewOrderedMap()
	parentMeta.Set("items_count", int64(len(items)))
	parentMeta.Set("total_tokens", int64(totalTokens))
	parentMeta.Set("num_sub_batches", int64(len(subBatches)))
	parentMeta.Set("is_parent", true)
	if len(docIDs) == 1 {
		parentMeta.Set("document_id", docIDs[0])
	}
	parentMetaText, err := pyjson.Dumps(parentMeta, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return nil, err
	}

	var payloads []*pyjson.OrderedMap

	table := e.Names.Table(ctx, "async_operations")
	err = banks.New(e).WriteInBank(ctx, req.RC, req.BankID, func(ctx context.Context, c *tx.Conn) error {
		payloads = nil
		if _, err := c.Exec(ctx, `
                        INSERT INTO `+table+` (operation_id, bank_id, operation_type, result_metadata, status)
                        VALUES ($1, $2, $3, $4, $5)
                        `, parentID, req.BankID, "batch_retain", parentMetaText, "pending"); err != nil {
			return err
		}
		for i, sub := range subBatches {
			n := i + 1
			if len(subBatches) > 1 {
				slog.InfoContext(ctx, fmt.Sprintf("Submitting child %d/%d: %d items, %s tokens", n, len(subBatches), len(sub),
					thousands(s.countTokens(sub))))
			}
			childID := ids.NewUUID().String()
			full := pyjson.NewOrderedMap()
			full.Set("type", "batch_retain")
			full.Set("operation_id", childID)
			full.Set("bank_id", req.BankID)
			contents := make([]any, len(sub))
			for j, it := range sub {
				contents[j] = payloadItem(it)
			}
			full.Set("contents", contents)
			if len(docTags) > 0 {
				full.Set("document_tags", strList(docTags))
			}
			if strategy != "" {
				full.Set("strategy", strategy)
			}
			submit.SetCaller(ctx, full)
			tracing.InjectTask(ctx, full)
			var childDocs []string
			for _, it := range sub {
				if d := get(it, "document_id"); pyval.Truthy(d) {
					ds, _ := d.(string)
					childDocs = append(childDocs, ds)
				}
			}
			meta := pyjson.NewOrderedMap()
			meta.Set("items_count", int64(len(sub)))
			meta.Set("parent_operation_id", parentID)
			meta.Set("sub_batch_index", int64(n))
			meta.Set("total_sub_batches", int64(len(subBatches)))
			var serializationKey *string
			if len(childDocs) == 1 {
				meta.Set("document_id", childDocs[0])
				serializationKey = &childDocs[0]
			}
			metaText, err := pyjson.Dumps(meta, pyjson.Options{EnsureASCII: true})
			if err != nil {
				return err
			}
			payloadText, err := pyjson.Dumps(full, pyjson.Options{EnsureASCII: true})
			if err != nil {
				return err
			}
			if _, err := c.Exec(ctx, `
                            INSERT INTO `+table+`
                                (operation_id, bank_id, operation_type, result_metadata, status,
                                 task_payload, serialization_key)
                            VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)
                            `, childID, req.BankID, "retain", metaText, "pending", payloadText, serializationKey); err != nil {
				return err
			}
			payloads = append(payloads, full)
		}
		return nil
	})
	if err != nil {
		var pg *pgconn.PgError
		if req.OperationID == "" || !errors.As(err, &pg) || pg.Code != "23505" {
			return nil, err
		}
		replay, rerr := s.resolveRetainReplay(ctx, req.OperationID, req.BankID)
		if rerr != nil {
			return nil, rerr
		}
		if replay != nil {
			return replay, nil
		}
		return nil, err
	}
	slog.InfoContext(ctx, fmt.Sprintf("Created parent operation %s with %d child sub-batch(es)", parentID, len(subBatches)))
	for _, full := range payloads {
		if err := s.storeTaskPayload(ctx, table, full); err != nil {
			return nil, err
		}
	}
	return &AsyncResult{OperationID: parentID, ItemsCount: len(items)}, nil
}

// storeTaskPayload is the task backend's store step: a no-op once the INSERT carried the payload.
func (s *Service) storeTaskPayload(ctx context.Context, table string, full *pyjson.OrderedMap) error {
	text, err := pyjson.Dumps(full, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	opID, _ := full.Get("operation_id")
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	_, err = c.Exec(ctx, `
                    UPDATE `+table+`
                    SET task_payload = $1::jsonb, updated_at = now()
                    WHERE operation_id = $2 AND task_payload IS NULL
                    `, text, opID)
	return err
}

// resolveRetainReplay is this bank's batch_retain parent under id (a retried submission), nil
// when the id is unused, or a conflict when another bank or operation type holds it.
func (s *Service) resolveRetainReplay(ctx context.Context, id, bankID string) (*AsyncResult, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	var rowBank, opType string
	var meta []byte
	err = c.QueryRow(ctx, `
                SELECT bank_id, operation_type, result_metadata
                FROM `+s.Engine.Names.Table(ctx, "async_operations")+`
                WHERE operation_id = $1
                `, id).Scan(&rowBank, &opType, &meta)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if rowBank != bankID || opType != "batch_retain" {
		return nil, &RetainOperationConflictError{Msg: "operation_id " + id + " is already in use"}
	}
	n := 0
	var md map[string]any
	if len(meta) > 0 && json.Unmarshal(meta, &md) == nil {
		switch v := md["items_count"].(type) {
		case float64:
			n = int(v)
		case string:
			n, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	return &AsyncResult{OperationID: id, ItemsCount: n}, nil
}

// payloadItem is the item as the task payload carries it: datetimes as ISO 8601 text.
func payloadItem(it pipeline.Item) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range it.All() {
		switch x := v.(type) {
		case pyiso.Zoned:
			v = x.Isoformat()
		case *pyiso.Zoned:
			v = x.Isoformat()
		}
		out.Set(k, v)
	}
	return out
}

func strList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

func pyIntList(l []int) string {
	parts := make([]string, len(l))
	for i, n := range l {
		parts[i] = strconv.Itoa(n)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

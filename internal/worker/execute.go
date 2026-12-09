package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/graphmaint"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
)

const embeddingsDownDefer = 60 * time.Second

var tasksBoundToBank = []string{"batch_retain", "file_convert_retain", "import_documents", "consolidation",
	"graph_maintenance", "refresh_mental_model"}

type portedTask struct {
	operationType string
	taskType      string
	// unportedPayloadKeys mark payloads whose extra step this port does not run yet.
	unportedPayloadKeys []string
	run                 func(x *Executor, ctx context.Context, t *Task, opID string) error
}

// ported are the task types this port runs, with the operation_type of their rows.
var ported = []portedTask{
	{operationType: "retain", taskType: "batch_retain", unportedPayloadKeys: []string{"_file_metadata"}, run: (*Executor).batchRetain},
	{operationType: "graph_maintenance", taskType: "graph_maintenance", run: (*Executor).graphMaintenance},
}

// PortedOnly is the claim of a worker that shares the queue with one running every task type:
// the rows of the ported task types, minus the payloads with a step this port does not run.
func PortedOnly() *queue.Allow {
	a := &queue.Allow{}
	for _, p := range ported {
		a.OperationTypes = append(a.OperationTypes, p.operationType)
		for _, k := range p.unportedPayloadKeys {
			if !slices.Contains(a.WithoutPayloadKeys, k) {
				a.WithoutPayloadKeys = append(a.WithoutPayloadKeys, k)
			}
		}
	}
	return a
}

// notPorted are the task types the engine runs that this port does not run yet (phase 4).
var notPorted = []string{"file_convert_retain", "import_documents", "export_documents", "export_bank", "import_bank",
	"clone_bank", "consolidation", "vector_index_maintenance", "refresh_mental_model",
	"knowledge_ingest", "webhook_delivery"}

// NotPortedError is a claimed task of a type this port does not run yet.
type NotPortedError struct{ Type string }

func (e *NotPortedError) Error() string   { return fmt.Sprintf("task type %s is not ported yet", e.Type) }
func (e *NotPortedError) PyClass() string { return "NotImplementedError" }

// Executor runs claimed tasks on the engine.
type Executor struct {
	Engine     *engine.Engine
	Banks      *banks.Service
	Retain     *entry.Service
	GraphMaint *graphmaint.Job
}

func (x *Executor) acquire(ctx context.Context) (*pool.Conn, error) {
	e := x.Engine
	return e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func payloadString(t *Task, key string) string {
	v, _ := t.Payload.Get(key)
	s, _ := v.(string)
	return s
}

// Execute runs t: a cancelled or deleted operation, or one whose bank is gone, is skipped;
// a bank-bound task runs bound to its bank's current life.
func (x *Executor) Execute(ctx context.Context, t *Task) error {
	if t.Schema != "" {
		ctx = fq.WithSchema(ctx, t.Schema)
	}
	taskType := payloadString(t, "type")
	opID := payloadString(t, "operation_id")
	if opID != "" {
		alive, err := x.operationLive(ctx, opID)
		switch {
		case err != nil:
			slog.ErrorContext(ctx, fmt.Sprintf("Failed to check operation status %s: %v", opID, err))
		case !alive:
			slog.InfoContext(ctx, "Skipping cancelled operation: "+opID)
			return nil
		}
	}
	bankID := payloadString(t, "bank_id")
	if bankID != "" && slices.Contains(tasksBoundToBank, taskType) {
		bound, err := x.Banks.BindJobBank(ctx, bankID)
		var gone *banks.BankDeletedError
		if errors.As(err, &gone) {
			slog.InfoContext(ctx, fmt.Sprintf("Skipping %s for deleted bank %s (operation %s)", taskType, bankID, opID))
			return nil
		}
		if err != nil {
			return err
		}
		ctx = bound
	}
	return x.dispatch(ctx, t, taskType, opID)
}

func (x *Executor) operationLive(ctx context.Context, opID string) (bool, error) {
	id, err := uuid.Parse(opID)
	if err != nil {
		return false, err
	}
	c, err := x.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer c.Release()
	var status string
	err = c.QueryRow(ctx, "SELECT status FROM "+x.Engine.Names.Table(ctx, "async_operations")+" WHERE operation_id = $1", id.String()).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return status != "cancelled", err
}

func (x *Executor) dispatch(ctx context.Context, t *Task, taskType, opID string) error {
	var err error
	i := slices.IndexFunc(ported, func(p portedTask) bool { return p.taskType == taskType })
	switch {
	case i >= 0:
		err = ported[i].run(x, ctx, t, opID)
	case slices.Contains(notPorted, taskType):
		err = &NotPortedError{Type: taskType}
	default:
		slog.ErrorContext(ctx, "Unknown task type: "+taskType)
		if opID != "" {
			x.deleteOperation(ctx, opID)
		}
		return nil
	}
	if err == nil {
		if opID != "" {
			operations.MarkCompleted(ctx, x.Engine, opID)
		}
		return nil
	}
	return x.classify(ctx, t, taskType, opID, err)
}

// classify turns a task's error into its outcome: a deferral for a provider quota or an
// embeddings outage, nothing for a deleted bank, a failed operation for a deterministic error,
// else a retry while retries remain and the error itself after that.
func (x *Executor) classify(ctx context.Context, t *Task, taskType, opID string, err error) error {
	var reset *llm.RateLimitResetError
	var down *embeddings.UnavailableError
	var gone *banks.BankDeletedError
	var retry *RetryAt
	var deferred *Defer
	switch {
	case errors.As(err, &reset):
		slog.WarnContext(ctx, fmt.Sprintf("Task deferred until provider quota resets at %s: %v", reset.RetryAt, err))
		return &Defer{At: reset.RetryAt, Reason: err.Error()}
	case errors.As(err, &down):
		slog.WarnContext(ctx, fmt.Sprintf("Task %s deferred, embeddings backend unavailable: %v", taskType, err))
		return &Defer{At: x.Engine.Clock.Now().UTC().Add(embeddingsDownDefer), Reason: err.Error()}
	case errors.As(err, &retry), errors.As(err, &deferred):
		return err
	case errors.As(err, &gone):
		slog.InfoContext(ctx, fmt.Sprintf("Dropping %s (operation %s): %v", taskType, opID, err))
		return nil
	}
	msg := FormatTaskError(err)
	slog.ErrorContext(ctx, fmt.Sprintf("Task execution failed: %s, error: %s", taskType, msg))
	if isNonRetryable(err) {
		slog.ErrorContext(ctx, fmt.Sprintf("Not retrying task %s (deterministic failure): %s", taskType, pyClassOf(err)))
		if opID != "" {
			operations.MarkFailed(ctx, x.Engine, opID, msg, "Traceback (most recent call last):\n"+msg+"\n")
		}
		return nil
	}
	if t.RetryCount < x.Engine.Config.Static.WorkerMaxRetries {
		backoff := time.Duration(x.Engine.Config.Static.WorkerTaskRetryBackoffSeconds) * time.Second
		return &RetryAt{At: x.Engine.Clock.Now().UTC().Add(backoff), Msg: msg}
	}
	return err
}

func pyClassOf(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && llm.PyClassOf(err) == "Exception" {
		return "PostgresError"
	}
	return llm.PyClassOf(err)
}

// isNonRetryable is a failure that a rerun repeats: an invalid retain request, a constraint
// violation other than a foreign key race, a poisoned embedding dimension, or a provider refusal
// of the content or the credentials.
func isNonRetryable(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23503" {
		return false
	}
	var invalid *entry.InvalidRetainRequestError
	if errors.As(err, &invalid) || (pg != nil && strings.HasPrefix(pg.Code, "23")) {
		return true
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "different vector dimensions") ||
		(strings.Contains(msg, "embedding") && strings.Contains(msg, "dimension") && strings.Contains(msg, "expected")) {
		return true
	}
	return llm.IsNonRetryable(err)
}

func (x *Executor) deleteOperation(ctx context.Context, opID string) {
	err := func() error {
		id, err := uuid.Parse(opID)
		if err != nil {
			return err
		}
		c, err := x.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		_, err = c.Exec(ctx, "DELETE FROM "+x.Engine.Names.Table(ctx, "async_operations")+" WHERE operation_id = $1", id.String())
		return err
	}()
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to delete async operation record %s: %v", opID, err))
	}
}

func (x *Executor) batchRetain(ctx context.Context, t *Task, opID string) error {
	bankID := payloadString(t, "bank_id")
	if bankID == "" {
		return errors.New("bank_id is required for batch retain task")
	}
	var items []pipeline.Item
	if v, ok := t.Payload.Get("contents"); ok {
		list, ok := v.([]any)
		if !ok {
			return fmt.Errorf("contents is a %T", v)
		}
		for _, it := range list {
			m, ok := it.(*pyjson.OrderedMap)
			if !ok {
				return fmt.Errorf("a content item is a %T", it)
			}
			items = append(items, m)
		}
	}
	var tags []string
	if v, ok := t.Payload.Get("document_tags"); ok && v != nil {
		l, _ := v.([]any)
		tags = []string{}
		for _, tag := range l {
			s, _ := tag.(string)
			tags = append(tags, s)
		}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[BATCH_RETAIN_TASK] Starting background batch retain for bank_id=%s, %d items, operation_id=%s", bankID, len(items), opID))
	appends := slices.ContainsFunc(items, func(it pipeline.Item) bool {
		v, _ := it.Get("update_mode")
		return v == "append"
	})
	if opID != "" && !appends {
		newer, err := x.supersedeByNewerRetain(ctx, opID)
		if err != nil {
			return err
		}
		if newer != "" {
			slog.InfoContext(ctx, fmt.Sprintf("[BATCH_RETAIN_TASK] Skipping retain %s for bank_id=%s: retain %s, sent after it, already replaced the document", opID, bankID, newer))
			return nil
		}
	}
	_, err := x.Retain.RetainBatchAsync(ctx, entry.Request{BankID: bankID, Items: items, RC: &engine.RequestContext{Internal: true},
		DocumentTags: tags, OperationID: opID, Strategy: payloadString(t, "strategy"),
		OutboxFactory: x.Retain.RetainOutboxFactory(bankID, opID)})
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "[BATCH_RETAIN_TASK] Completed background batch retain for bank_id="+bankID)
	return nil
}

// supersedeByNewerRetain finds the completed retain of the same document submitted after opID and
// records it as opID's result_metadata.superseded_by; "" when there is none.
func (x *Executor) supersedeByNewerRetain(ctx context.Context, opID string) (string, error) {
	id, err := uuid.Parse(opID)
	if err != nil {
		return "", err
	}
	table := x.Engine.Names.Table(ctx, "async_operations")
	c, err := x.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer c.Release()
	var newer uuid.UUID
	err = c.QueryRow(ctx, "SELECT newer.operation_id FROM "+table+" me "+
		"JOIN "+table+" newer "+
		"ON newer.bank_id = me.bank_id AND newer.serialization_key = me.serialization_key "+
		"AND newer.operation_type = me.operation_type "+
		"WHERE me.operation_id = $1 AND newer.status = 'completed' "+
		"AND (newer.created_at > me.created_at "+
		"OR (newer.created_at = me.created_at AND newer.operation_id > me.operation_id)) "+
		"LIMIT 1", id.String()).Scan(&newer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	md := pyjson.NewOrderedMap()
	md.Set("superseded_by", newer.String())
	text, err := pyjson.Dumps(md, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return "", err
	}
	if _, err := c.Exec(ctx, "UPDATE "+table+" SET result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $2::jsonb "+
		"WHERE operation_id = $1", id.String(), text); err != nil {
		return "", err
	}
	return newer.String(), nil
}

func (x *Executor) graphMaintenance(ctx context.Context, t *Task, opID string) error {
	bankID := payloadString(t, "bank_id")
	if bankID == "" {
		return errors.New("bank_id is required for graph_maintenance task")
	}
	var op *string
	if opID != "" {
		op = &opID
	}
	_, err := x.GraphMaint.Run(ctx, bankID, &engine.RequestContext{Internal: true}, op)
	return err
}

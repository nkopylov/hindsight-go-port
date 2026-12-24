package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/graphmaint"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/parsers"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/internal/transfer"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

var tasksBoundToBank = []string{"batch_retain", "file_convert_retain", "import_documents", "consolidation",
	"graph_maintenance", "refresh_mental_model", "delete_documents"}

type portedTask struct {
	operationType string
	taskType      string
	run           func(x *Executor, ctx context.Context, t *Task, opID string) error
	// completes: run marks the operation completed itself.
	completes bool
}

// ported are the task types this port runs, with the operation_type of their rows.
var ported = []portedTask{
	{operationType: "retain", taskType: "batch_retain", run: (*Executor).batchRetain},
	{operationType: "graph_maintenance", taskType: "graph_maintenance", run: (*Executor).graphMaintenance},
	{operationType: "consolidation", taskType: "consolidation", run: (*Executor).runConsolidation, completes: true},
	{operationType: "refresh_mental_model", taskType: "refresh_mental_model", run: (*Executor).runRefresh, completes: true},
	{operationType: "webhook_delivery", taskType: "webhook_delivery", run: (*Executor).webhookDelivery},
	{operationType: "session_sync", taskType: "session_sync", run: (*Executor).sessionSync},
	{operationType: "delete_documents", taskType: "delete_documents", run: (*Executor).deleteDocuments},
	{operationType: "export_documents", taskType: "export_documents", run: transferTask((*transfer.Service).RunExportDocuments)},
	{operationType: "import_documents", taskType: "import_documents", run: transferTask((*transfer.Service).RunImportDocuments)},
	{operationType: "export_bank", taskType: "export_bank", run: transferTask((*transfer.Service).RunExportBank)},
	{operationType: "import_bank", taskType: "import_bank", run: transferTask((*transfer.Service).RunImportBank)},
	{operationType: "clone_bank", taskType: "clone_bank", run: transferTask((*transfer.Service).RunCloneBank)},
	{operationType: "knowledge_ingest", taskType: "knowledge_ingest", run: (*Executor).knowledgeIngest},
	{operationType: "file_convert_retain", taskType: "file_convert_retain", run: (*Executor).fileConvertRetain, completes: true},
}

// PortedOnly is the claim of a worker that shares the queue with one running every task type:
// the rows of the ported task types.
func PortedOnly() *queue.Allow {
	a := &queue.Allow{}
	for _, p := range ported {
		a.OperationTypes = append(a.OperationTypes, p.operationType)
	}
	return a
}

// notPorted are the task types the engine runs that this port does not run (D9, DV-09).
var notPorted = []string{"vector_index_maintenance"}

// NotPorted are the task types of the original that this port does not run.
func NotPorted() []string { return slices.Clone(notPorted) }

// NotPortedError is a claimed task of a type this port does not run.
type NotPortedError struct{ Type string }

func (e *NotPortedError) Error() string   { return fmt.Sprintf("task type %s is not ported yet", e.Type) }
func (e *NotPortedError) PyClass() string { return "NotImplementedError" }

// MentalModelRefresher runs a claimed refresh_mental_model task and, on success, completes its
// operation itself.
type MentalModelRefresher func(ctx context.Context, t *Task, opID string) error

// Executor runs claimed tasks on the engine.
type Executor struct {
	Engine     *engine.Engine
	Banks      *banks.Service
	Retain     *entry.Service
	GraphMaint *graphmaint.Job
	// RefreshMentalModel runs refresh_mental_model tasks; nil fails them as not ported.
	RefreshMentalModel MentalModelRefresher
	// Consolidation runs consolidation tasks; nil fails them as not ported.
	Consolidation *consolidation.Runner
	// Transfer runs the export, import and clone tasks.
	Transfer *transfer.Service
	// Webhooks sends webhook_delivery tasks; nil fails them with "HTTP client not initialized".
	Webhooks *webhooks.Client
	// Audit writes one "system" audit_log row per dispatched task; nil writes none.
	Audit *audit.Logger
	// SessionSync runs session_sync tasks for (bank, session); nil fails them as not ported.
	SessionSync func(ctx context.Context, bankID, sessionID string) error
	// KnowledgeIngest runs knowledge_ingest tasks; nil fails them as not ported.
	KnowledgeIngest func(ctx context.Context, payload *pyjson.OrderedMap, retryCount int) error
	// Parsers convert uploaded files.
	Parsers *parsers.Registry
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

func transferTask(run func(*transfer.Service, context.Context, *pyjson.OrderedMap, string) error) func(*Executor, context.Context, *Task, string) error {
	return func(x *Executor, ctx context.Context, t *Task, opID string) error {
		if x.Transfer == nil {
			return &NotPortedError{Type: payloadString(t, "type")}
		}
		return run(x.Transfer, ctx, t.Payload, opID)
	}
}

// Execute runs t: a cancelled or deleted operation, or one whose bank is gone, is skipped;
// a bank-bound task runs bound to its bank's current life.
func (x *Executor) Execute(ctx context.Context, t *Task) error {
	if t.Schema != "" {
		ctx = fq.WithSchema(ctx, t.Schema)
	}
	if user, key := payloadString(t, "_tenant_id"), payloadString(t, "_api_key_id"); user != "" || key != "" {
		ctx = apikey.WithCaller(ctx, apikey.Caller{Schema: t.Schema, TenantID: user, KeyID: key})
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
			if len(foldMemberIDs(t)) > 1 {
				return &tasks.DeferOperation{At: x.Engine.Clock.Now().UTC(), Reason: "a folded retain was cancelled"}
			}
			return nil
		}
	}
	ctx = engine.WithOperation(llm.WithBackgroundOperation(ctx, opID), opID)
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
	return x.dispatch(tracing.ExtractTask(ctx, t.Payload), t, taskType, opID)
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

// dispatch runs t's handler, records its outcome and audits the task.
func (x *Executor) dispatch(ctx context.Context, t *Task, taskType, opID string) error {
	audited := x.startAudit(ctx, t, taskType)
	status, err := x.runTask(ctx, t, taskType, opID)
	audited(status, opID)
	return err
}

// startAudit opens the audit entry of t; the returned func writes it with the task's outcome, ""
// for a task that neither completed nor was dropped.
func (x *Executor) startAudit(ctx context.Context, t *Task, taskType string) func(status, opID string) {
	action := taskType
	if action == "" {
		action = "unknown"
	}
	var bankID *string
	if b, ok := t.Payload.Get("bank_id"); ok {
		if s, ok := b.(string); ok {
			bankID = &s
		}
	}
	if x.Audit == nil || !x.Audit.ShouldLog(ctx, action, bankID) {
		return func(string, string) {}
	}
	r := &audit.Record{Action: action, Transport: "system", BankID: bankID, StartedAt: x.Audit.Now(), Request: t.Payload}
	return func(status, opID string) {
		if status != "" {
			var op any
			if opID != "" {
				op = opID
			}
			resp, _ := json.Marshal(map[string]any{"status": status, "operation_id": op})
			r.ResponseJSON = resp
		}
		at := x.Audit.Now()
		r.EndedAt = &at
		x.Audit.Log(ctx, r)
	}
}

func (x *Executor) runTask(ctx context.Context, t *Task, taskType, opID string) (status string, err error) {
	stage.Set(ctx, "task."+taskType)
	i := slices.IndexFunc(ported, func(p portedTask) bool { return p.taskType == taskType })
	switch {
	case i >= 0:
		if err = ported[i].run(x, ctx, t, opID); err == nil && ported[i].completes {
			return "completed", nil
		}
	case slices.Contains(notPorted, taskType):
		err = &NotPortedError{Type: taskType}
	default:
		slog.ErrorContext(ctx, "Unknown task type: "+taskType)
		if opID != "" {
			x.deleteOperation(ctx, opID)
		}
		return "", nil
	}
	if err == nil {
		if opID != "" {
			operations.MarkCompleted(ctx, x.Engine, opID)
		}
		return "completed", nil
	}
	if ctx.Err() != nil {
		// A cancelled task (wall-clock ceiling or shutdown) skips the engine's outcome handling.
		return "", err
	}
	out := x.classify(ctx, t, taskType, opID, err)
	if out == nil && pyerrors.IsInstance(err, "BankDeletedError") {
		return "dropped", nil
	}
	return "", out
}

func (x *Executor) classify(ctx context.Context, t *Task, taskType, opID string, err error) error {
	s := &x.Engine.Config.Static
	classType := taskType
	var np *NotPortedError
	if errors.As(err, &np) {
		// Only the generic retry/fail path, so an unported consolidation does not back off forever.
		classType = ""
	}
	task := tasks.Task{Type: classType, BankID: payloadString(t, "bank_id"), HasOperation: opID != "",
		RetryCount: t.RetryCount, MaxRetries: s.WorkerMaxRetries,
		RetryBackoff: time.Duration(s.WorkerTaskRetryBackoffSeconds) * time.Second, Now: x.Engine.Clock.Now().UTC()}
	out := tasks.Classify(ctx, task, err, &effects{x: x, t: t, opID: opID})
	switch o := out.(type) {
	case *Defer:
		slog.WarnContext(ctx, fmt.Sprintf("Task %s deferred until %s: %s", taskType, o.At, o.Reason))
	case *RetryAt:
		slog.ErrorContext(ctx, fmt.Sprintf("Task execution failed: %s, error: %s", taskType, o.Msg))
	}
	return out
}

func (x *Executor) markFailed(ctx context.Context, opID, msg string) {
	operations.MarkFailed(ctx, x.Engine, opID, msg, "Traceback (most recent call last):\n"+msg+"\n")
}

// effects are the engine's writes while it classifies a failure of t.
type effects struct {
	x    *Executor
	t    *Task
	opID string
}

func (f *effects) MarkFailed(ctx context.Context, msg string) {
	slog.ErrorContext(ctx, "Task execution failed, marking it failed: "+msg)
	f.x.markFailed(ctx, f.opID, msg)
}

func (f *effects) fire(ctx context.Context, event string, data *pyjson.OrderedMap) {
	x := f.x
	ev := outbox.NewEvent(event, payloadString(f.t, "bank_id"), f.opID, "failed", x.Engine.Clock.Now().UTC(), data)
	c, err := x.acquire(ctx)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to queue webhook deliveries for event %s: %v", event, err))
		return
	}
	defer c.Release()
	outbox.NewManager(x.Engine).FireEvent(ctx, c.Conn, ev)
}

func (f *effects) ConsolidationFailed(ctx context.Context, msg string) {
	data := pyjson.NewOrderedMap()
	data.Set("error_message", msg)
	f.fire(ctx, outbox.EventConsolidationCompleted, data)
}

func (f *effects) RefreshFailed(ctx context.Context, err error, msg string) {
	outcome, reason := "refresh_failed_error", "unexpected_error"
	if r, ok := pyerrors.Outer(err).(*tasks.MentalModelRefreshError); ok {
		outcome, reason = r.Outcome, r.Reason
	}
	data := pyjson.NewOrderedMap()
	data.Set("mental_model_id", payloadString(f.t, "mental_model_id"))
	data.Set("outcome", outcome)
	data.Set("failure_reason", reason)
	data.Set("error_message", msg)
	f.fire(ctx, outbox.EventMentalModelRefreshed, data)
}

func (f *effects) PauseAutomaticRefresh(ctx context.Context) {
	f.x.pauseAutomaticRefresh(ctx, payloadString(f.t, "bank_id"), payloadString(f.t, "mental_model_id"))
}

func (f *effects) OtherPendingConsolidation(ctx context.Context) string {
	x := f.x
	bankID := payloadString(f.t, "bank_id")
	other, err := func() (string, error) {
		id, err := uuid.Parse(f.opID)
		if err != nil {
			return "", err
		}
		c, err := x.acquire(ctx)
		if err != nil {
			return "", err
		}
		defer c.Release()
		var other uuid.UUID
		err = c.QueryRow(ctx, otherPendingConsolidationSQL(x.Engine.Names.Table(ctx, "async_operations")), bankID, id.String()).Scan(&other)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return other.String(), err
	}()
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to check for other pending consolidation ops for bank %s: %v", bankID, err))
		return ""
	}
	if other != "" {
		slog.InfoContext(ctx, fmt.Sprintf("Consolidation %s for bank %s hit transient error; consolidation %s is already pending for "+
			"this bank — skipping retry, marking superseded.", f.opID, bankID, other))
	}
	return other
}

func otherPendingConsolidationSQL(table string) string {
	return `
                    SELECT operation_id FROM ` + table + `
                    WHERE bank_id = $1
                      AND operation_type = 'consolidation'
                      AND status = 'pending'
                      AND operation_id != $2
                    LIMIT 1
                    `
}

func supersededSQL(table string) string {
	return "UPDATE " + table + " " +
		"SET status = 'cancelled', error_message = $2, updated_at = NOW(), completed_at = NOW(), " +
		"result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $3::jsonb " +
		"WHERE operation_id = $1 AND status NOT IN ('completed', 'failed', 'cancelled')"
}

func (f *effects) MarkSuperseded(ctx context.Context, supersededBy, msg string) {
	x := f.x
	err := func() error {
		id, err := uuid.Parse(f.opID)
		if err != nil {
			return err
		}
		md := pyjson.NewOrderedMap()
		md.Set("superseded_by", supersededBy)
		text, err := pyjson.Dumps(md, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		c, err := x.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		_, err = c.Exec(ctx, supersededSQL(x.Engine.Names.Table(ctx, "async_operations")), id.String(), pyfmt.Slice(msg, 0, 5000), text)
		return err
	}()
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Failed to mark consolidation %s superseded: %v", f.opID, err))
	}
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
	itemOpIDs, folded, err := itemOperationIDs(t, opID, len(items))
	if err != nil {
		return err
	}
	for i, it := range items {
		if v, _ := it.Get("update_mode"); v == "append" && i < len(itemOpIDs) {
			c := pyjson.NewOrderedMap()
			for k, v := range it.All() {
				c.Set(k, v)
			}
			c.Set("append_operation_id", itemOpIDs[i])
			items[i] = c
		}
	}
	submitted, err := x.submittedOperationIDs(ctx, itemOpIDs)
	if err != nil {
		return err
	}
	eventOpID, eventItemOpIDs := opID, []string(nil)
	if len(submitted) > 0 {
		eventOpID = submitted[0]
	}
	if folded {
		eventItemOpIDs = submitted
	}
	members := foldMemberIDs(t)
	counts := make([]int, len(members))
	for _, id := range itemOpIDs {
		if i := slices.Index(members, id); i >= 0 {
			counts[i]++
		}
	}
	_, err = x.Retain.RetainBatchAsync(ctx, entry.Request{BankID: bankID, Items: items, RC: &engine.RequestContext{Internal: true},
		DocumentTags: tags, OperationID: opID, Strategy: payloadString(t, "strategy"), FoldMembers: members, FoldItems: counts,
		OutboxFactory: x.Retain.RetainOutboxFactoryItems(bankID, eventOpID, eventItemOpIDs)})
	if err != nil {
		return err
	}
	if err := x.recordUploadedFile(ctx, t, bankID, items); err != nil {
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

func (x *Executor) runConsolidation(ctx context.Context, t *Task, opID string) error {
	if x.Consolidation == nil {
		return &NotPortedError{Type: "consolidation"}
	}
	result, err := x.consolidation(ctx, t)
	if err != nil {
		return err
	}
	if opID != "" {
		operations.MarkCompletedAndFireWebhook(ctx, x.Engine, outbox.NewManager(x.Engine), operations.Completion{
			OperationID: opID, BankID: payloadString(t, "bank_id"), Status: "completed", Result: result})
	}
	return nil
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

// ExecutableOnly is every task type this worker runs; the deployed claim, PortedOnly, has them all.
func ExecutableOnly() *queue.Allow { return PortedOnly() }

func (x *Executor) runRefresh(ctx context.Context, t *Task, opID string) error {
	if x.RefreshMentalModel == nil {
		return &NotPortedError{Type: "refresh_mental_model"}
	}
	return x.RefreshMentalModel(ctx, t, opID)
}

func (x *Executor) sessionSync(ctx context.Context, t *Task, _ string) error {
	if x.SessionSync == nil {
		return &NotPortedError{Type: "session_sync"}
	}
	return x.SessionSync(ctx, payloadString(t, "bank_id"), payloadString(t, "session_id"))
}

func (x *Executor) knowledgeIngest(ctx context.Context, t *Task, _ string) error {
	if x.KnowledgeIngest == nil {
		return &NotPortedError{Type: "knowledge_ingest"}
	}
	return x.KnowledgeIngest(ctx, t.Payload, t.RetryCount)
}

func (x *Executor) webhookDelivery(ctx context.Context, t *Task, _ string) error {
	d, err := webhooks.ParseDelivery(t.Payload, t.RetryCount, t.OperationID)
	if err != nil {
		return err
	}
	dl := &webhooks.Deliverer{Signing: true, Now: x.Engine.Clock.Now, Record: x.recordDeliveryAttempt}
	if x.Webhooks != nil {
		dl.Client = x.Webhooks
	}
	return dl.Deliver(ctx, d)
}

func deliveryMetadataSQL(table string) string {
	return "UPDATE " + table + " SET result_metadata = $2::jsonb, updated_at = now() WHERE operation_id = $1"
}

func (x *Executor) recordDeliveryAttempt(ctx context.Context, opID string, a webhooks.Attempt) {
	err := func() error {
		meta, err := webhooks.AttemptMetadata(a, x.Engine.Clock.Now())
		if err != nil {
			return err
		}
		id, err := uuid.Parse(opID)
		if err != nil {
			return err
		}
		c, err := x.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		_, err = c.Exec(ctx, deliveryMetadataSQL(x.Engine.Names.Table(ctx, "async_operations")), id.String(), meta)
		return err
	}()
	if err != nil {
		slog.DebugContext(ctx, fmt.Sprintf("Failed to update webhook delivery metadata: %v", err))
	}
}

package documents

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// BulkDeleteBatch is how many documents one transaction of a bulk delete removes.
var BulkDeleteBatch = 100

// EmptySelectorMsg refuses a bulk delete without a filter.
const EmptySelectorMsg = "Select documents by document_ids, id_prefix, tags or metadata"

// DeleteCounts is what a bulk delete removes, counted once across the whole selection.
type DeleteCounts struct {
	Documents, MemoryUnits, Observations, SourcesRequeued int
}

// tally counts distinct ids across batches: an observation fed by two selected documents counts
// once, and a requeued fact counts only if it is not itself deleted.
type tally struct {
	documents, memoryUnits int
	observations           map[string]bool
	deletedSources         map[string]bool
	coSources              map[string]bool
}

func newTally() *tally {
	return &tally{observations: map[string]bool{}, deletedSources: map[string]bool{}, coSources: map[string]bool{}}
}

func (t *tally) add(documents int, unitIDs []uuid.UUID, units int64, obs []pg.SourcedObservation) {
	t.documents += documents
	t.memoryUnits += int(units)
	for _, u := range unitIDs {
		t.deletedSources[u.String()] = true
	}
	for _, o := range obs {
		t.observations[o.ID] = true
		for _, src := range o.Sources {
			t.coSources[src] = true
		}
	}
}

func (t *tally) counts() DeleteCounts {
	requeued := 0
	for src := range t.coSources {
		if !t.deletedSources[src] {
			requeued++
		}
	}
	return DeleteCounts{Documents: t.documents, MemoryUnits: t.memoryUnits, Observations: len(t.observations), SourcesRequeued: requeued}
}

func batches(ids []string) [][]string {
	var out [][]string
	for start := 0; start < len(ids); start += BulkDeleteBatch {
		out = append(out, ids[start:min(start+BulkDeleteBatch, len(ids))])
	}
	return out
}

func (s *Service) selectForDelete(ctx context.Context, bankID string, sel pg.DocumentSelector) ([]string, error) {
	if sel.IsEmpty() {
		return nil, &engine.ErrValue{Msg: EmptySelectorMsg}
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return s.store.SelectDocumentIDs(ctx, c.Conn, bankID, sel)
}

// PreviewDelete is what DeleteMany would remove for sel, read in the same batches and written nowhere.
func (s *Service) PreviewDelete(ctx context.Context, rc *engine.RequestContext, bankID string, sel pg.DocumentSelector) (DeleteCounts, error) {
	ctx, err := s.e.BankWide(ctx, rc, "bulk delete documents", bankID, plugin.DeleteDocument)
	if err != nil {
		return DeleteCounts{}, err
	}
	ids, err := s.selectForDelete(ctx, bankID, sel)
	if err != nil {
		return DeleteCounts{}, err
	}
	t := newTally()
	for _, batch := range batches(ids) {
		err := func() error {
			c, err := s.acquire(ctx)
			if err != nil {
				return err
			}
			defer c.Release()
			unitIDs, units, err := s.store.DocumentsSourceUnits(ctx, c.Conn, bankID, batch)
			if err != nil {
				return err
			}
			obs, err := s.store.ObservationsForSources(ctx, c.Conn, bankID, unitIDs)
			if err != nil {
				return err
			}
			t.add(len(batch), unitIDs, units, obs)
			return nil
		}()
		if err != nil {
			return DeleteCounts{}, err
		}
	}
	return t.counts(), nil
}

// SubmitDelete queues one delete_documents operation for sel; the worker resolves the selection.
func (s *Service) SubmitDelete(ctx context.Context, rc *engine.RequestContext, bankID string, sel pg.DocumentSelector) (*submit.Result, error) {
	ctx, err := s.e.BankWide(ctx, rc, "bulk delete documents", bankID, plugin.DeleteDocument)
	if err != nil {
		return nil, err
	}
	if sel.IsEmpty() {
		return nil, &engine.ErrValue{Msg: EmptySelectorMsg}
	}
	payload := pyjson.NewOrderedMap()
	payload.Set("selector", SelectorPayload(sel))
	return submit.Submit(ctx, s.e, submit.Request{BankID: bankID, OperationType: "delete_documents", TaskType: "delete_documents",
		TaskPayload: payload})
}

func anyList(l []string) any {
	if l == nil {
		return nil
	}
	out := make([]any, len(l))
	for i, v := range l {
		out[i] = v
	}
	return out
}

// SelectorPayload is sel as the task payload stores it.
func SelectorPayload(sel pg.DocumentSelector) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("document_ids", anyList(sel.DocumentIDs))
	if sel.IDPrefix != nil {
		m.Set("id_prefix", *sel.IDPrefix)
	} else {
		m.Set("id_prefix", nil)
	}
	m.Set("tags", anyList(sel.Tags))
	m.Set("tags_match", string(sel.TagsMatch))
	if sel.Metadata != nil {
		md := pyjson.NewOrderedMap()
		for k, v := range sel.Metadata {
			md.Set(k, v)
		}
		m.Set("metadata", md)
	} else {
		m.Set("metadata", nil)
	}
	return m
}

type deletedBatch struct {
	deleted     []string
	unitIDs     []uuid.UUID
	units       int64
	obs         []pg.SourcedObservation
	invalidated int
	orphaned    []string
}

// DeleteMany deletes every document sel matches with Delete's cascade, BulkDeleteBatch documents
// per transaction, and queues the bank's follow-up work once at the end. With an operation id
// the running counts go into its result_metadata after each batch.
func (s *Service) DeleteMany(ctx context.Context, rc *engine.RequestContext, bankID string, sel pg.DocumentSelector, operationID string) (DeleteCounts, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return DeleteCounts{}, err
	}
	deleteTraces := s.e.Config.Static.LLMTraceDeleteWithDocument
	if deleteTraces && s.FlushTraces != nil {
		s.FlushTraces()
	}
	ids, err := s.selectForDelete(ctx, bankID, sel)
	if err != nil {
		return DeleteCounts{}, err
	}
	t := newTally()
	invalidated := 0
	anyDeleted, anyUnits := false, false
	for _, batch := range batches(ids) {
		var done deletedBatch
		err := pool.Retry(ctx, pool.DefaultMaxRetries, func(ctx context.Context) error {
			var err error
			done, err = s.deleteBatch(ctx, bankID, batch, deleteTraces)
			return err
		})
		if err != nil {
			return DeleteCounts{}, err
		}
		s.banks.DeleteFilesQuietly(ctx, done.orphaned, nil)
		t.add(len(done.deleted), done.unitIDs, done.units, done.obs)
		invalidated += done.invalidated
		anyDeleted = anyDeleted || len(done.deleted) > 0
		anyUnits = anyUnits || len(done.unitIDs) > 0
		if operationID != "" {
			s.recordProgress(ctx, operationID, t.counts(), len(ids))
		}
	}
	if anyDeleted {
		s.banks.InvalidateStats(ctx, bankID)
	}
	if invalidated > 0 {
		if err := s.consolidateAfter(ctx, rc, bankID, "bulk document deletion", nil); err != nil {
			return DeleteCounts{}, err
		}
	}
	if anyDeleted {
		submit.RefreshesForRetractedGrounding(ctx, s.e, rc, bankID)
	}
	if anyUnits {
		if _, err := submit.GraphMaintenance(ctx, s.e, rc, bankID, nil, true); err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Failed to submit graph maintenance after bulk document deletion for %s: %v", bankID, err))
		}
		_, _ = submit.VectorIndexMaintenance(ctx, s.e, rc, bankID, false)
	}
	return t.counts(), nil
}

// deleteBatch is one transaction of DeleteMany, with Delete's steps and lock order run once for
// the batch: the bank row, the documents in id order, then their memories.
func (s *Service) deleteBatch(ctx context.Context, bankID string, documentIDs []string, deleteTraces bool) (deletedBatch, error) {
	var out deletedBatch
	c, err := s.acquire(ctx)
	if err != nil {
		return out, err
	}
	defer c.Release()
	err = c.Transaction(ctx, func(ctx context.Context) error {
		out = deletedBatch{}
		if _, err := c.Exec(ctx, "SELECT bank_id FROM "+s.e.Names.Table(ctx, "banks")+" WHERE bank_id = $1 FOR NO KEY UPDATE", bankID); err != nil {
			return err
		}
		if err := s.store.LockDocumentRows(ctx, c.Conn, bankID, documentIDs); err != nil {
			return err
		}
		var err error
		if out.unitIDs, out.units, err = s.store.DocumentsSourceUnits(ctx, c.Conn, bankID, documentIDs); err != nil {
			return err
		}
		if len(out.unitIDs) > 0 {
			if out.obs, err = s.store.ObservationsForSources(ctx, c.Conn, bankID, out.unitIDs); err != nil {
				return err
			}
			if out.invalidated, err = s.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bankID, out.unitIDs, nil); err != nil {
				return err
			}
			if _, err := s.store.EnqueueRelinkVictims(ctx, c.Conn, bankID, out.unitIDs, false); err != nil {
				return err
			}
			if _, err := s.store.EnqueueEntityPruneCandidates(ctx, c.Conn, bankID, out.unitIDs); err != nil {
				return err
			}
		}
		var keys []string
		if out.deleted, keys, err = s.store.DeleteDocumentsRows(ctx, c.Conn, bankID, documentIDs, out.unitIDs); err != nil {
			return err
		}
		if len(out.deleted) > 0 && deleteTraces {
			if err := s.store.DeleteDocumentsTraces(ctx, c.Conn, bankID, out.deleted, out.unitIDs); err != nil {
				return err
			}
		}
		if len(out.unitIDs) > 0 {
			n, err := s.store.DeleteStaleObservationsForMemories(ctx, c.Conn, bankID, out.unitIDs, nil)
			if err != nil {
				return err
			}
			out.invalidated += n
		}
		out.orphaned = append([]string{}, keys...)
		for _, id := range out.deleted {
			dropped, err := s.store.DropDocumentAttachments(ctx, c.Conn, bankID, id)
			if err != nil {
				return err
			}
			out.orphaned = append(out.orphaned, dropped...)
		}
		return nil
	})
	return out, err
}

// recordProgress merges the running counts into the operation's result_metadata; a failure is logged.
func (s *Service) recordProgress(ctx context.Context, operationID string, n DeleteCounts, selected int) {
	progress := pyjson.NewOrderedMap()
	progress.Set("documents", n.Documents)
	progress.Set("memory_units", n.MemoryUnits)
	progress.Set("observations", n.Observations)
	progress.Set("sources_requeued", n.SourcesRequeued)
	progress.Set("documents_selected", selected)
	err := func() error {
		text, err := pyjson.Dumps(progress, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		id, err := uuid.Parse(operationID)
		if err != nil {
			return err
		}
		c, err := s.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		_, err = c.Exec(ctx, "UPDATE "+s.e.Names.Table(ctx, "async_operations")+
			" SET result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $1::jsonb WHERE operation_id = $2", text, id.String())
		return err
	}()
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to record progress on operation %s: %v", operationID, err))
	}
}

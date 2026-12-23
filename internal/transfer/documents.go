package transfer

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
)

const (
	importDocumentBatch = 50
	// One insert's size is facts x embedding width, and Postgres takes messages up to 1 GB.
	importFactBatch        = 2000
	importObservationBatch = 500
)

// documentsResult is what importing documents did.
type documentsResult struct {
	Documents, Skipped, Facts         int
	Observations, ObservationsSkipped int
	MentalModels, Pages               int
	SkippedIDs                        []string
	RemappedIDs                       *pyjson.OrderedMap
	// units are the new unit ids of each imported document's facts, "" for a dropped one.
	units map[string][]string
	// unitIDs maps the source unit ids the caller asked for to the new ones.
	unitIDs map[string]string
}

type outboxFactory func([]pipeline.Item) pipeline.OutboxFunc

// importDocuments replays the archive's documents and observations into the bank, and its
// mental models and pages when it carries them.
func (s *Service) importDocuments(ctx context.Context, a *archive, bankID, onConflict string, outbox outboxFactory) (*documentsResult, error) {
	if _, err := a.manifest(); err != nil {
		return nil, err
	}
	models, err := a.rowList("mental_models.json")
	if err != nil {
		return nil, err
	}
	pages, err := decodeList(a, "knowledge_pages.json", decodePage)
	if err != nil {
		return nil, err
	}
	if len(pages) > 0 && len(models) == 0 {
		return nil, &engine.ErrValue{Msg: "Pages require their backing mental models in the transfer archive"}
	}
	for _, r := range models {
		r.Set("bank_id", bankID)
	}
	keep := map[string]bool{}
	for _, r := range models {
		if err := addReferencedIDs(keep, r); err != nil {
			return nil, err
		}
	}
	res, err := s.replayDocuments(ctx, a, bankID, onConflict, outbox, keep)
	if err != nil {
		return nil, err
	}
	if len(models) > 0 {
		for _, r := range models {
			remapEvidence(r, res.unitIDs)
		}
		if res.MentalModels, err = s.restoreMentalModels(ctx, bankID, models, pages, false); err != nil {
			return nil, err
		}
		if res.Pages, err = s.restorePages(ctx, bankID, pages); err != nil {
			return nil, err
		}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[transfer] Imported %d document(s), %d fact(s), %d observation(s) into bank %s "+
		"(%d docs skipped, %d observations skipped, %d mental model(s), %d page(s))",
		res.Documents, res.Facts, res.Observations, bankID, res.Skipped, res.ObservationsSkipped, res.MentalModels, res.Pages))
	return res, nil
}

var uuidPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// addReferencedIDs adds every uuid in the row, nested JSON text included: the unit ids a later
// remap can ask for.
func addReferencedIDs(ids map[string]bool, row *pyjson.OrderedMap) error {
	text, err := pyjson.Dumps(row, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	for _, id := range uuidPattern.FindAllString(text, -1) {
		ids[id] = true
	}
	return nil
}

func (s *Service) replayDocuments(ctx context.Context, a *archive, bankID, onConflict string, outbox outboxFactory, keep map[string]bool) (*documentsResult, error) {
	set, err := s.settings(ctx, bankID)
	if err != nil {
		return nil, err
	}
	res := &documentsResult{SkippedIDs: []string{}, RemappedIDs: pyjson.NewOrderedMap(), units: map[string][]string{}, unitIDs: map[string]string{}}
	var batch []*document
	facts := 0
	flush := func() error {
		err := s.importBatch(ctx, bankID, batch, onConflict, outbox, set, keep, res)
		batch, facts = nil, 0
		return err
	}
	for d, err := range a.documents() {
		if err != nil {
			return nil, err
		}
		if len(batch) > 0 && (len(batch) >= importDocumentBatch || facts+len(d.Facts) > importFactBatch) {
			if err := flush(); err != nil {
				return nil, err
			}
		}
		batch = append(batch, d)
		facts += len(d.Facts)
	}
	if len(batch) > 0 {
		if err := flush(); err != nil {
			return nil, err
		}
	}
	if err := s.importObservations(ctx, a, bankID, keep, res); err != nil {
		return nil, err
	}
	return res, nil
}

func (s *Service) importBatch(ctx context.Context, bankID string, batch []*document, onConflict string, outbox outboxFactory,
	set *pipeline.Settings, keep map[string]bool, res *documentsResult) error {
	batchIDs := make([]string, len(batch))
	for i, d := range batch {
		batchIDs[i] = d.ID
	}
	recs, err := s.queryRecords(ctx, "SELECT id FROM "+s.Engine.Names.StoreTable(ctx, "documents")+" WHERE bank_id = $1 AND id = ANY($2)", bankID, batchIDs)
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for _, r := range recs {
		existing[r.Get("id").(string)] = true
	}
	var docs []*document
	var in []pipeline.ImportDocument
	var items []pipeline.Item
	for _, d := range batch {
		target := d.ID
		if existing[d.ID] {
			switch onConflict {
			case "skip":
				res.Skipped++
				res.SkippedIDs = append(res.SkippedIDs, d.ID)
				continue
			case "new-id":
				target = ids.NewUUID().String()
				res.RemappedIDs.Set(d.ID, target)
			}
		}
		docs = append(docs, d)
		in = append(in, s.pipelineDocument(d, target))
		tags := make([]any, len(d.Tags))
		for i, t := range d.Tags {
			tags[i] = t
		}
		items = append(items, object("document_id", target, "tags", tags))
	}
	if len(docs) == 0 {
		return nil
	}
	var fire pipeline.OutboxFunc
	if outbox != nil {
		fire = outbox(items)
	}
	units, err := s.Pipeline.ImportDocuments(ctx, bankID, in, set, fire)
	if err != nil {
		return err
	}
	for i, d := range docs {
		res.Documents++
		res.units[d.ID] = units[i]
		for ordinal, id := range units[i] {
			if id == "" {
				continue
			}
			res.Facts++
			if src := d.Facts[ordinal].SourceID; src != nil && keep[*src] {
				res.unitIDs[*src] = id
			}
		}
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (s *Service) pipelineDocument(d *document, target string) pipeline.ImportDocument {
	out := pipeline.ImportDocument{ID: target, Text: deref(d.OriginalText), RetainParams: d.RetainParams, Tags: d.Tags, CreatedAt: d.CreatedAt}
	for _, c := range d.Chunks {
		out.Chunks = append(out.Chunks, extract.ChunkMetadata{ChunkText: c.Text, ChunkIndex: int(c.Index)})
	}
	for _, f := range d.Facts {
		e := extract.ExtractedFact{FactText: f.Text, FactType: f.FactType, Entities: f.Entities, OccurredStart: f.OccurredStart,
			OccurredEnd: f.OccurredEnd, ChunkIndex: pipeline.NoChunk, Context: deref(f.Context), Metadata: f.Metadata, Tags: f.Tags,
			MentionedAt: s.mentionedAt(f.OccurredStart, f.MentionedAt, f.EventDate), ObservationScopes: f.ObservationScopes}
		if f.ChunkIndex != nil {
			e.ChunkIndex = int(*f.ChunkIndex)
		}
		var legacy []extract.CausalRelation
		for _, r := range f.CausalRelations {
			if r.RelationType == links.CausedBy {
				e.CausalRelations = append(e.CausalRelations, r)
			} else {
				legacy = append(legacy, r)
			}
		}
		out.Facts = append(out.Facts, e)
		out.LegacyRelations = append(out.LegacyRelations, legacy)
		out.Lifecycles = append(out.Lifecycles, pipeline.FactLifecycle{CreatedAt: f.CreatedAt, ConsolidatedAt: f.ConsolidatedAt, FailedAt: f.FailedAt})
	}
	return out
}

// mentionedAt is mentioned, else for an undated memory its event date or now: the event_date
// column is derived from occurred_start or mentioned_at and takes no NULL.
func (s *Service) mentionedAt(start, mentioned, event *pyiso.Zoned) *pyiso.Zoned {
	switch {
	case start != nil || mentioned != nil:
		return mentioned
	case event != nil:
		return event
	}
	now := pipeline.NowIn(s.Engine.Clock.Now(), pyiso.UTC)
	return &now
}

// resolved is an observation with the new unit ids of its sources.
type resolved struct {
	*observation
	sources []string
}

// importObservations inserts the observations whose sources were all imported. They are not
// merged with observations the bank already has.
func (s *Service) importObservations(ctx context.Context, a *archive, bankID string, keep map[string]bool, res *documentsResult) error {
	var batch []resolved
	for v, err := range a.items("observations.json") {
		if err != nil {
			return err
		}
		o, err := decodeObservation(v)
		if err != nil {
			return err
		}
		var sources []string
		for _, ref := range o.Sources {
			units := res.units[ref.DocumentID]
			if ref.Index >= 0 && ref.Index < int64(len(units)) && units[ref.Index] != "" {
				sources = append(sources, units[ref.Index])
			}
		}
		if len(sources) == 0 || len(sources) < len(o.Sources) {
			res.ObservationsSkipped++
			continue
		}
		batch = append(batch, resolved{o, sources})
		if len(batch) >= importObservationBatch {
			if err := s.writeObservations(ctx, bankID, batch, keep, res); err != nil {
				return err
			}
			batch = nil
		}
	}
	if len(batch) == 0 {
		return nil
	}
	return s.writeObservations(ctx, bankID, batch, keep, res)
}

func (s *Service) writeObservations(ctx context.Context, bankID string, batch []resolved, keep map[string]bool, res *documentsResult) error {
	texts := make([]string, len(batch))
	for i, o := range batch {
		texts[i] = o.Text
	}
	vectors, err := s.Pipeline.EmbedInBatches(ctx, texts)
	if err != nil {
		return err
	}
	return s.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		live, err := s.liveUnits(ctx, c, bankID, batch)
		if err != nil {
			return err
		}
		var kept []resolved
		var facts []store.ProcessedFact
		for i, o := range batch {
			var missing []string
			for _, id := range o.sources {
				if !live[id] {
					missing = append(missing, id)
				}
			}
			if len(missing) > 0 {
				slog.WarnContext(ctx, fmt.Sprintf("[transfer] Skipping observation for bank %s: %d of %d source units are missing (%s)",
					bankID, len(missing), len(o.sources), strings.Join(missing, ", ")))
				res.ObservationsSkipped++
				continue
			}
			kept = append(kept, o)
			facts = append(facts, store.ProcessedFact{FactText: o.Text, FactType: "observation", Embedding: float32s(vectors[i]),
				OccurredStart: o.OccurredStart, OccurredEnd: o.OccurredEnd, MentionedAt: s.mentionedAt(o.OccurredStart, o.MentionedAt, o.EventDate),
				Metadata: pyjson.NewOrderedMap(), Tags: o.Tags, ObservationScopes: o.ObservationScopes, AttachmentIDs: []string{}})
		}
		if len(kept) == 0 {
			return nil
		}
		units, err := s.Pipeline.Store.InsertFactsBatch(ctx, c, bankID, facts, nil)
		if err != nil {
			return err
		}
		t := s.Engine.Names.StoreTable(ctx, "memory_units")
		var all []string
		for i, o := range kept {
			var event *time.Time
			if o.EventDate != nil {
				e := o.EventDate.Time()
				event = &e
			}
			if _, err := c.Exec(ctx, "UPDATE "+t+` SET created_at = COALESCE($1, created_at), event_date = COALESCE($2, event_date),
                source_memory_ids = $3::text[]::uuid[], proof_count = $4 WHERE id = $5 AND bank_id = $6`,
				o.CreatedAt, event, o.sources, o.ProofCount, units[i], bankID); err != nil {
				return err
			}
			all = append(all, o.sources...)
		}
		if _, err := c.Exec(ctx, "UPDATE "+t+" SET consolidated_at = COALESCE(consolidated_at, now()) WHERE bank_id = $1 AND id = ANY($2::text[]::uuid[])",
			bankID, all); err != nil {
			return err
		}
		for i, o := range kept {
			if o.SourceID != nil && keep[*o.SourceID] {
				res.unitIDs[*o.SourceID] = units[i]
			}
		}
		res.Observations += len(kept)
		return nil
	})
}

func (s *Service) liveUnits(ctx context.Context, c *tx.Conn, bankID string, batch []resolved) (map[string]bool, error) {
	var all []string
	for _, o := range batch {
		all = append(all, o.sources...)
	}
	rows, err := c.Query(ctx, "SELECT id FROM "+s.Engine.Names.StoreTable(ctx, "memory_units")+" WHERE bank_id = $1 AND id = ANY($2::text[]::uuid[])", bankID, all)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	live := map[string]bool{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		live[id.String()] = true
	}
	return live, rows.Err()
}

func float32s(v []float64) []float32 {
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(x)
	}
	return out
}

// restoreMentalModels writes the mental model rows with embeddings of this server's model and
// counts those no page is backed by.
func (s *Service) restoreMentalModels(ctx context.Context, bankID string, rows []*pyjson.OrderedMap, pages []*page, decoded bool) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	texts := make([]string, len(rows))
	for i, r := range rows {
		texts[i] = textOf(r, "name") + " " + textOf(r, "content")
	}
	vectors, err := s.Pipeline.EmbedInBatches(ctx, texts)
	if err != nil {
		return 0, err
	}
	backing := map[string]bool{}
	for _, p := range pages {
		if deref(p.MentalModelID) != "" {
			backing[*p.MentalModelID] = true
		}
	}
	standalone, err := standaloneModels(rows, backing)
	if err != nil {
		return 0, err
	}
	if _, err := s.restoreRows(ctx, nil, "mental_models", seqOf(rows), decoded); err != nil {
		return 0, err
	}
	set := ""
	if sv := s.modelSearchVector(); sv != "" {
		set = ", search_vector = " + sv
	}
	sql := "UPDATE " + s.Engine.Names.StoreTable(ctx, "mental_models") + " SET embedding = $3::vector" + set + " WHERE bank_id = $1 AND id = $2"
	err = s.with(ctx, func(c *pool.Conn) error {
		for i, r := range rows {
			id, _ := r.Get("id")
			if _, err := c.Exec(ctx, sql, bankID, pyStr(id), embed.ToPgvector(float32s(vectors[i]))); err != nil {
				return err
			}
		}
		return nil
	})
	return len(standalone), err
}

func textOf(r *pyjson.OrderedMap, k string) string {
	v, _ := r.Get(k)
	if v == nil {
		return ""
	}
	return pyStr(v)
}

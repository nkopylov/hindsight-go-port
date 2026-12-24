package graphview

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Service reads and assembles the memory graph over the engine's pool.
type Service struct {
	e     *engine.Engine
	banks *banks.Service
	store *pg.Store
}

func New(e *engine.Engine, b *banks.Service) *Service {
	return &Service{e: e, banks: b, store: pg.New(e.Names)}
}

// Get is the graph answer for the bank's memories passing q (q.BankID is required).
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, q pg.GraphQuery) (*pyjson.OrderedMap, error) {
	ctx, scope, err := s.e.Scoped(ctx, rc, q.BankID, plugin.GetGraphData)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, q.BankID); err != nil {
		return nil, err
	}
	q.Groups = scope.Narrow(q.Groups)
	c, err := s.e.Pool.AcquireWithRetry(ctx, time.Duration(s.e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return nil, err
	}
	view, err := s.store.GraphView(ctx, c.Conn, q)
	c.Release()
	if err != nil {
		return nil, err
	}
	units := make([]Unit, len(view.Units))
	for i, r := range view.Units {
		units[i] = Unit{
			ID:              r.Get("id").(uuid.UUID).String(),
			Text:            r.Get("text").(string),
			EventDate:       timePtr(r.Get("event_date")),
			Context:         strPtr(r.Get("context")),
			OccurredStart:   timePtr(r.Get("occurred_start")),
			OccurredEnd:     timePtr(r.Get("occurred_end")),
			MentionedAt:     timePtr(r.Get("mentioned_at")),
			DocumentID:      strPtr(r.Get("document_id")),
			ChunkID:         strPtr(r.Get("chunk_id")),
			FactType:        r.Get("fact_type").(string),
			Tags:            stringArray(r.Get("tags")),
			CreatedAt:       timePtr(r.Get("created_at")),
			SourceMemoryIDs: stringArray(r.Get("source_memory_ids")),
		}
		if n, ok := r.Get("proof_count").(int64); ok {
			units[i].ProofCount = &n
		}
	}
	links := make([]Link, len(view.Links))
	for i, r := range view.Links {
		links[i] = Link{From: r.Get("from_unit_id").(uuid.UUID).String(), To: r.Get("to_unit_id").(uuid.UUID).String(),
			LinkType: r.Get("link_type").(string), Weight: r.Get("weight").(float64), EntityName: strPtr(r.Get("entity_name"))}
	}
	rows := make([]EntityRow, len(view.EntityRows))
	for i, r := range view.EntityRows {
		rows[i] = EntityRow{UnitID: r.Get("unit_id").(uuid.UUID).String(), EntityID: r.Get("entity_id").(uuid.UUID).String(),
			CanonicalName: r.Get("canonical_name").(string)}
	}
	return Assemble(units, links, rows, view.Total, q.Limit, MaxEdges), nil
}

func timePtr(v any) *time.Time {
	if t, ok := v.(time.Time); ok {
		return &t
	}
	return nil
}

func strPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

// stringArray is an array column as strings; NULL is nil.
func stringArray(v any) []string {
	xs, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, len(xs))
	for i, x := range xs {
		switch e := x.(type) {
		case string:
			out[i] = e
		case uuid.UUID:
			out[i] = e.String()
		}
	}
	return out
}

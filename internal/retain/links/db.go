package links

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const (
	DefaultTimeWindowHours = 24
	temporalLateralBatch   = 500
	InsertChunkSize        = 5000
)

// ANNTuning are the SET LOCAL GUCs of the retain-side ANN probe for a vector extension;
// iterativeScan off drops the iterative-scan GUCs, rejected names a GUC the server refused.
func ANNTuning(ext string, iterativeScan bool, rejected func(string) bool) [][2]string {
	if ext != "pgvector" {
		return nil
	}
	settings := [][2]string{{"hnsw.ef_search", "60"}}
	if iterativeScan {
		settings = append(settings, [2]string{"hnsw.iterative_scan", "off"})
	}
	var out [][2]string
	for _, s := range settings {
		if rejected == nil || !rejected(s[0]) {
			out = append(out, s)
		}
	}
	return out
}

// InsertLinks writes links in lock order (LockOrderKey), chunkSize rows per statement; a link
// whose endpoint no longer exists is dropped, a duplicate of an existing link is ignored.
func InsertLinks(ctx context.Context, s *pg.Store, c *tx.Conn, links []Link, bankID string, chunkSize int) error {
	if len(links) == 0 {
		return nil
	}
	sorted := slices.Clone(links)
	SortByLockOrder(sorted)
	r := pg.LinkRows{}
	for _, l := range sorted {
		r.From = append(r.From, l.From)
		r.To = append(r.To, l.To)
		r.Types = append(r.Types, l.Type)
		r.Weights = append(r.Weights, l.Weight)
		r.EntityIDs = append(r.EntityIDs, l.EntityID)
	}
	return s.BulkInsertLinks(ctx, c, r, bankID, NilEntityUUID, chunkSize)
}

// CreateTemporalLinks links each of the units (in the open transaction) to its nearest
// same-fact-type units in event_date, both from the database and within the batch, capped per
// unit, and inserts them; it returns the number of links written (duplicates included).
func CreateTemporalLinks(ctx context.Context, s *pg.Store, c *tx.Conn, bankID string, unitIDs []string, windowHours int) (int, error) {
	links, err := TemporalLinksForNewUnits(ctx, s, c, bankID, unitIDs, windowHours)
	if err != nil {
		return 0, err
	}
	if err := InsertLinks(ctx, s, c, links, bankID, InsertChunkSize); err != nil {
		return 0, err
	}
	return len(links), nil
}

// TemporalLinksForNewUnits are the temporal links CreateTemporalLinks writes.
func TemporalLinksForNewUnits(ctx context.Context, s *pg.Store, c *tx.Conn, bankID string, unitIDs []string, windowHours int) ([]Link, error) {
	if len(unitIDs) == 0 {
		return nil, nil
	}
	recs, err := s.FetchUnitDates(ctx, c, unitIDs)
	if err != nil {
		return nil, err
	}
	pos := map[string]int{}
	var units []Unit
	for _, r := range recs {
		id := r.Get("id").(uuid.UUID).String()
		u := Unit{ID: id, FactType: r.Get("fact_type").(string)}
		if t, ok := r.Get("event_date").(time.Time); ok {
			t = t.UTC()
			u.EventDate = &t
		}
		if i, ok := pos[id]; ok {
			units[i] = u
			continue
		}
		pos[id] = len(units)
		units = append(units, u)
	}
	var ids, types []string
	var dates []time.Time
	for _, u := range units {
		if u.EventDate != nil {
			ids = append(ids, u.ID)
			dates = append(dates, *u.EventDate)
			types = append(types, u.FactType)
		}
	}
	var links []Link
	if len(ids) > 0 {
		rows, err := s.FetchTemporalNeighbors(ctx, c, bankID, ids, dates, types, MaxTemporalLinksPerUnit, temporalLateralBatch)
		if err != nil {
			return nil, err
		}
		window := float64(windowHours)
		for _, r := range rows {
			h, err := decimalFloat(r.Get("time_diff_hours"))
			if err != nil {
				return nil, err
			}
			links = append(links, Link{From: r.Get("from_id").(string), To: r.Get("id").(uuid.UUID).String(),
				Type: TypeTemporal, Weight: max(0.3, 1.0-h/window)})
		}
	}
	if len(units) > 1 {
		links = append(links, WithinBatchTemporal(units, windowHours, MaxTemporalLinksPerUnit)...)
	}
	return CapPerUnit(links, MaxTemporalLinksPerUnit), nil
}

func decimalFloat(v any) (float64, error) {
	d, ok := v.(pg.Decimal)
	if !ok {
		return 0, fmt.Errorf("time_diff_hours: want numeric, got %T", v)
	}
	return strconv.ParseFloat(string(d), 64)
}

// factTypeSetOrder is the order CPython 3.12 iterates set(factTypes) in under PYTHONHASHSEED=0
// for the memory fact types; other types follow in first-seen order (P2-DV-24).
func factTypeSetOrder(factTypes []string) []string {
	var seen []string
	for _, ft := range factTypes {
		if !slices.Contains(seen, ft) {
			seen = append(seen, ft)
		}
	}
	has := func(ft string) bool { return slices.Contains(seen, ft) }
	at := func(ft string) int { return slices.Index(seen, ft) }
	var known []string
	switch {
	case has("experience") && has("world") && has("observation") && at("observation") < at("world"):
		known = []string{"world", "experience", "observation"}
	default:
		for _, ft := range []string{"experience", "world", "observation"} {
			if has(ft) {
				known = append(known, ft)
			}
		}
	}
	for _, ft := range seen {
		if !slices.Contains(known, ft) {
			known = append(known, ft)
		}
	}
	return known
}

// ComputeSemanticLinksANN probes the bank's units of the same fact type nearest to each seed
// embedding (topK per seed) and keeps those with similarity (clamped to [0, 1]) >= threshold, as
// seed -> unit semantic links; a nil factTypes means all world. Seeds are paired by position and
// the shortest of unitIDs, embeddings and factTypes bounds them.
func ComputeSemanticLinksANN(ctx context.Context, s *pg.Store, c *tx.Conn, bankID string, unitIDs []string, embeddings [][]float32,
	factTypes []string, topK int, threshold float64, tuning [][2]string) ([]Link, error) {
	if len(unitIDs) == 0 || len(embeddings) == 0 {
		return []Link{}, nil
	}
	texts := make([]string, len(embeddings))
	for i, e := range embeddings {
		texts[i] = embed.ToPgvector(e)
	}
	return ComputeSemanticLinksANNText(ctx, s, c, bankID, unitIDs, texts, factTypes, topK, threshold, tuning)
}

// ComputeSemanticLinksANNText is ComputeSemanticLinksANN with the seed embeddings already in
// pgvector text form (as read back from the database).
func ComputeSemanticLinksANNText(ctx context.Context, s *pg.Store, c *tx.Conn, bankID string, unitIDs []string, embeddings []string,
	factTypes []string, topK int, threshold float64, tuning [][2]string) ([]Link, error) {
	links := []Link{}
	if len(unitIDs) == 0 || len(embeddings) == 0 {
		return links, nil
	}
	if factTypes == nil {
		factTypes = slices.Repeat([]string{"world"}, len(unitIDs))
	}
	n := min(len(unitIDs), len(embeddings), len(factTypes))
	seeds := make([]pg.ANNSeed, n)
	for i := range n {
		seeds[i] = pg.ANNSeed{UnitID: unitIDs[i], Embedding: embeddings[i], FactType: factTypes[i]}
	}
	rows, err := s.ANNRows(ctx, c, bankID, seeds, factTypeSetOrder(factTypes), topK, tuning)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		sim, ok := r.Get("similarity").(float64)
		if !ok {
			continue
		}
		sim = min(1.0, max(0.0, sim))
		if sim >= threshold {
			links = append(links, Link{From: r.Get("from_id").(string), To: r.Get("to_id").(string), Type: TypeSemantic, Weight: sim})
		}
	}
	return links, nil
}

// CreateSemanticLinks inserts the within-batch semantic links of the units followed by the
// precomputed ANN links; it returns how many links it wrote (duplicates included).
func CreateSemanticLinks(ctx context.Context, s *pg.Store, c *tx.Conn, bankID string, unitIDs []string, embeddings [][]float32,
	threshold float64, precomputed []Link) (int, error) {
	if len(unitIDs) == 0 || len(embeddings) == 0 {
		return 0, nil
	}
	all := append(SemanticWithinBatch(unitIDs, embeddings, DefaultSemanticTopK, threshold), precomputed...)
	if err := InsertLinks(ctx, s, c, all, bankID, InsertChunkSize); err != nil {
		return 0, err
	}
	return len(all), nil
}

// CreateCausalLinks inserts the canonical (caused_by) causal links of the facts' relations; it
// returns how many links it wrote.
func CreateCausalLinks(ctx context.Context, s *pg.Store, c *tx.Conn, bankID string, unitIDs []string,
	relationsPerFact [][]CausalRelation) (int, error) {
	links, err := CausalLinks(unitIDs, relationsPerFact, CanonicalCausalTypes)
	if err != nil {
		return 0, err
	}
	if err := InsertLinks(ctx, s, c, links, bankID, InsertChunkSize); err != nil {
		return 0, err
	}
	return len(links), nil
}

// CreateRetainLinks writes a retain's temporal, semantic (unless semantic is false: deferred to
// the final ANN pass) and causal links in one insert, so their endpoints lock in one ascending pass.
func CreateRetainLinks(ctx context.Context, s *pg.Store, c *tx.Conn, bankID string, unitIDs []string, embeddings [][]float32,
	semantic bool, threshold float64, precomputed []Link, relationsPerFact [][]CausalRelation) error {
	all, err := TemporalLinksForNewUnits(ctx, s, c, bankID, unitIDs, DefaultTimeWindowHours)
	if err != nil {
		return err
	}
	if semantic && len(unitIDs) > 0 && len(embeddings) > 0 {
		all = append(all, SemanticWithinBatch(unitIDs, embeddings, DefaultSemanticTopK, threshold)...)
		all = append(all, precomputed...)
	}
	causal, err := CausalLinks(unitIDs, relationsPerFact, CanonicalCausalTypes)
	if err != nil {
		return err
	}
	return InsertLinks(ctx, s, c, append(all, causal...), bankID, InsertChunkSize)
}

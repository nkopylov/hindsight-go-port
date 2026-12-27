package pg

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

const (
	// TemporalPoolSize is how many ANN candidates each fact type's temporal pool fetches.
	TemporalPoolSize = 60
	// TemporalPerSourceLimit caps the links spreading follows from one source unit.
	TemporalPerSourceLimit = 10
	// TemporalEntryPoints is how many pool rows per fact type start the spreading.
	TemporalEntryPoints = 10
	// TemporalCoverageBuckets is how many equal slices of the window entry points are spread over.
	TemporalCoverageBuckets = 8

	temporalBatchSize     = 20
	temporalMaxIterations = 5
	temporalDecay         = 0.7
	temporalContinueAbove = 0.2
	entryNoDateProximity  = 0.5
	spreadNoDateProximity = 0.3
	parentDefaultTemporal = 0.5
)

var temporalCausalBoost = map[string]float64{"causes": 2.0, "caused_by": 2.0, "enables": 1.5, "prevents": 1.5}

const temporalPoolCols = "id, text, context, event_date, occurred_start, occurred_end, mentioned_at, " +
	"fact_type, proof_count, document_id, chunk_id, tags, metadata"

// TemporalQuery is the temporal arm of one recall: the window [Start, End] and the similarity
// floor its entry points and spread neighbours must clear.
type TemporalQuery struct {
	QueryEmbedding string
	BankID         string
	FactTypes      []string
	Start          time.Time
	End            time.Time
	Threshold      float64
	RecallFilter
}

// asUTC reads a naive time as UTC.
func asUTC(t time.Time) time.Time {
	if t.Location() != pyfmt.Naive {
		return t
	}
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}

// Window is the query's window with naive bounds read as UTC.
func (q TemporalQuery) Window() (time.Time, time.Time) { return asUTC(q.Start), asUTC(q.End) }

// TemporalPoolSQL builds the UNION ALL of one similarity-ranked, window-filtered arm per fact
// type, each capped at TemporalPoolSize.
func (s *Store) TemporalPoolSQL(ctx context.Context, q TemporalQuery) (Statement, error) {
	tagsClause, groupsClause, window, filterArgs, err := q.filterSQL(6, "")
	if err != nil {
		return Statement{}, err
	}
	table := s.Table(ctx, "memory_units")
	arms := make([]string, 0, len(q.FactTypes))
	for _, ft := range q.FactTypes {
		arms = append(arms, `(
        SELECT * FROM (
        SELECT `+temporalPoolCols+`, 1 - distance AS similarity FROM (
        SELECT `+temporalPoolCols+`, embedding <=> $1::vector AS distance
        FROM `+table+`
        WHERE bank_id = $2
          AND fact_type = '`+ft+`'
          AND embedding IS NOT NULL
          AND (
              (occurred_start IS NOT NULL AND occurred_end IS NOT NULL
               AND occurred_start <= $4 AND occurred_end >= $3)
              OR
              (mentioned_at IS NOT NULL AND mentioned_at BETWEEN $3 AND $4)
              OR
              (occurred_start IS NOT NULL AND occurred_start BETWEEN $3 AND $4)
              OR
              (occurred_end IS NOT NULL AND occurred_end BETWEEN $3 AND $4)
          )
          `+tagsClause+`
          `+groupsClause+`
          `+window+`
        ORDER BY distance
        LIMIT `+strconv.Itoa(TemporalPoolSize)+`
        ) nearest
        ) temporal_`+ft+`
        WHERE similarity >= $5
        )`)
	}
	start, end := q.Window()
	args := append([]any{q.QueryEmbedding, q.BankID, start, end, q.Threshold}, filterArgs...)
	return Statement{SQL: strings.Join(arms, "\nUNION ALL\n"), Args: args}, nil
}

// TemporalNeighborsSQL builds one spreading step: the strongest temporal and causal links out of
// batchIDs, at most TemporalPerSourceLimit per source, to units of factType that pass the
// similarity floor and the filter. Equal weights are ordered by target content (RP-3h).
func (s *Store) TemporalNeighborsSQL(ctx context.Context, q TemporalQuery, factType string, batchIDs []string) (Statement, error) {
	tagsClause, groupsClause, window, filterArgs, err := q.filterSQL(7, "mu.")
	if err != nil {
		return Statement{}, err
	}
	links, units := s.Table(ctx, "memory_links"), s.Table(ctx, "memory_units")
	sql := `
                SELECT src.from_unit_id, mu.id, mu.text, mu.context, mu.event_date, mu.occurred_start, mu.occurred_end, mu.mentioned_at, mu.fact_type, mu.document_id, mu.chunk_id, mu.tags, mu.metadata, mu.proof_count,
                       l.weight, l.link_type,
                       1 - (mu.embedding <=> $1::vector) AS similarity
                FROM unnest($2::uuid[]) AS src(from_unit_id)
                CROSS JOIN LATERAL (
                    SELECT ml.to_unit_id, ml.weight, ml.link_type
                    FROM ` + links + ` ml
                    JOIN ` + units + ` mt ON mt.id = ml.to_unit_id
                    WHERE ml.from_unit_id = src.from_unit_id
                      AND ml.link_type IN ('temporal', 'causes', 'caused_by', 'enables', 'prevents')
                      AND ml.weight >= 0.1
                    ORDER BY ml.weight DESC, mt.text COLLATE "C", mt.fact_type, mt.occurred_start NULLS FIRST,
                             mt.mentioned_at NULLS FIRST, mt.chunk_id COLLATE "C" NULLS FIRST, ml.link_type, ml.to_unit_id
                    LIMIT $5
                ) l
                JOIN ` + units + ` mu ON mu.id = l.to_unit_id
                WHERE mu.bank_id = $6
                  AND mu.fact_type = $3
                  AND mu.embedding IS NOT NULL
                  AND (1 - (mu.embedding <=> $1::vector)) >= $4
                  ` + tagsClause + `
                  ` + groupsClause + `
                  ` + window + `
                `
	args := append([]any{q.QueryEmbedding, batchIDs, factType, q.Threshold, TemporalPerSourceLimit, q.BankID}, filterArgs...)
	return Statement{SQL: sql, Args: args}, nil
}

func unixMicros(t time.Time) int64 { return t.Unix()*1_000_000 + int64(t.Nanosecond()/1000) }

// finiteMicros is the value in microseconds, false when unset or a year-1/9999 placeholder.
func finiteMicros(t *time.Time) (int64, bool) {
	if t == nil || t.Year() == 1 || t.Year() == 9999 {
		return 0, false
	}
	return unixMicros(*t), true
}

// coalesceDate is the unit's effective time: occurred_start, else mentioned_at, else occurred_end.
func coalesceDate(r *recall.RetrievalResult) (int64, bool) {
	for _, t := range []*time.Time{r.OccurredStart, r.MentionedAt, r.OccurredEnd} {
		if us, ok := finiteMicros(t); ok {
			return us, true
		}
	}
	return 0, false
}

// rowProximity is how close a unit's time is to the window [startUS, endUS], false when it has
// no date: a span with both occurred ends is on time when it overlaps the window, else scored from
// its nearest end; otherwise the one known end, else when it was mentioned.
func rowProximity(r *recall.RetrievalResult, startUS, endUS int64) (float64, bool) {
	start, okStart := finiteMicros(r.OccurredStart)
	end, okEnd := finiteMicros(r.OccurredEnd)
	if okStart && okEnd {
		if start <= endUS && end >= startUS {
			return 1.0, true
		}
		when := start
		if end < startUS {
			when = end
		}
		return windowProximity(when, startUS, endUS), true
	}
	when, ok := start, okStart
	if !ok {
		when, ok = end, okEnd
	}
	if !ok {
		when, ok = finiteMicros(r.MentionedAt)
	}
	if !ok {
		return 0, false
	}
	return windowProximity(when, startUS, endUS), true
}

// windowProximity is 1 inside the window, falling linearly with the distance to its nearest edge
// to 0 at half the window's length; 0 outside a window of no length.
func windowProximity(when, startUS, endUS int64) float64 {
	if startUS <= when && when <= endUS {
		return 1.0
	}
	halfWindowDays := pyfmt.TotalSeconds(endUS-startUS) / 86400 / 2
	if halfWindowDays <= 0 {
		return 0.0
	}
	edge := endUS
	if when < startUS {
		edge = startUS
	}
	daysOutside := math.Abs(pyfmt.TotalSeconds(when-edge)) / 86400
	return 1.0 - min(daysOutside/halfWindowDays, 1.0)
}

func similarityOf(r *recall.RetrievalResult) float64 {
	if r.Similarity == nil {
		return 0
	}
	return *r.Similarity
}

func sortBySimilarityDesc(rs []*recall.RetrievalResult) {
	slices.SortStableFunc(rs, func(a, b *recall.RetrievalResult) int { return cmp.Compare(similarityOf(b), similarityOf(a)) })
}

// SelectWithTemporalCoverage picks limit entry points from a similarity-ranked pool: the window
// is cut into nBuckets equal slices, and the best row of every populated slice is taken before
// any slice gives a second, each tier strongest first.
func SelectWithTemporalCoverage(pool []*recall.RetrievalResult, start, end time.Time, limit, nBuckets int) []*recall.RetrievalResult {
	if len(pool) <= limit {
		return slices.Clone(pool)
	}
	ranked := slices.Clone(pool)
	sortBySimilarityDesc(ranked)
	startUS := unixMicros(start)
	span := pyfmt.TotalSeconds(unixMicros(end) - startUS)
	bucket := func(r *recall.RetrievalResult) int {
		d, ok := coalesceDate(r)
		if !ok || span <= 0 {
			return 0
		}
		f := pyfmt.TotalSeconds(d-startUS) / span * float64(nBuckets)
		switch {
		case f >= float64(nBuckets-1):
			return nBuckets - 1
		case f < 0:
			return 0
		}
		return int(f)
	}
	var order []int
	buckets := map[int][]*recall.RetrievalResult{}
	for _, r := range ranked {
		b := bucket(r)
		if _, ok := buckets[b]; !ok {
			order = append(order, b)
		}
		buckets[b] = append(buckets[b], r)
	}
	var selected []*recall.RetrievalResult
	for tier := 0; len(selected) < limit; tier++ {
		var tierRows []*recall.RetrievalResult
		for _, b := range order {
			if len(buckets[b]) > tier {
				tierRows = append(tierRows, buckets[b][tier])
			}
		}
		if len(tierRows) == 0 {
			break
		}
		sortBySimilarityDesc(tierRows)
		for _, r := range tierRows {
			if len(selected) < limit {
				selected = append(selected, r)
			}
		}
	}
	return selected
}

// temporalProximity is rowProximity, or noDate when the unit has no date.
func temporalProximity(r *recall.RetrievalResult, startUS, endUS int64, noDate float64) float64 {
	if p, ok := rowProximity(r, startUS, endUS); ok {
		return p
	}
	return noDate
}

// orderedScores is the spreading's temporal score per unit id, in insertion order.
type orderedScores struct {
	ids   []string
	score map[string]float64
}

func (o *orderedScores) set(id string, v float64) {
	if _, ok := o.score[id]; !ok {
		o.ids = append(o.ids, id)
	}
	o.score[id] = v
}

type spreadTarget struct {
	rec        Record
	res        *recall.RetrievalResult
	propagated float64
}

// searchTemporal runs the temporal arm: the window-filtered pool, coverage-spread entry points per
// fact type, then up to temporalMaxIterations rounds of spreading over temporal and causal links
// while budget lasts.
func (s *Store) searchTemporal(ctx context.Context, c *tx.Conn, q TemporalQuery, budget int) (map[string][]*recall.RetrievalResult, error) {
	out := map[string][]*recall.RetrievalResult{}
	if len(q.FactTypes) == 0 {
		return out, nil
	}
	stmt, err := s.TemporalPoolSQL(ctx, q)
	if err != nil {
		return nil, err
	}
	recs, err := fetchRecall(ctx, c, stmt)
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		for _, ft := range q.FactTypes {
			out[ft] = []*recall.RetrievalResult{}
		}
		return out, nil
	}
	poolByType := make(map[string][]*recall.RetrievalResult, len(q.FactTypes))
	for _, ft := range q.FactTypes {
		poolByType[ft] = nil
	}
	for _, r := range recs {
		res, err := retrievalFromRecord(r)
		if err != nil {
			return nil, err
		}
		if rows, ok := poolByType[res.FactType]; ok {
			poolByType[res.FactType] = append(rows, res)
		}
	}
	start, end := q.Window()
	startUS, endUS := unixMicros(start), unixMicros(end)
	entries := make(map[string][]*recall.RetrievalResult, len(poolByType))
	for ft, rows := range poolByType {
		entries[ft] = SelectWithTemporalCoverage(rows, start, end, TemporalEntryPoints, TemporalCoverageBuckets)
	}
	for _, ft := range q.FactTypes {
		results, err := s.spreadTemporal(ctx, c, q, ft, entries[ft], budget, startUS, endUS)
		if err != nil {
			return nil, err
		}
		out[ft] = results
	}
	return out, nil
}

func (s *Store) spreadTemporal(ctx context.Context, c *tx.Conn, q TemporalQuery, ft string, entryPoints []*recall.RetrievalResult, budget int, startUS, endUS int64) ([]*recall.RetrievalResult, error) {
	results := []*recall.RetrievalResult{}
	if len(entryPoints) == 0 {
		return results, nil
	}
	visited := map[string]bool{}
	scores := &orderedScores{score: map[string]float64{}}
	for _, ep := range entryPoints {
		visited[ep.ID] = true
		prox := temporalProximity(ep, startUS, endUS, entryNoDateProximity)
		r := *ep
		r.TemporalScore, r.TemporalProximity = &prox, &prox
		results = append(results, &r)
		scores.set(ep.ID, 1.0)
	}
	propagated := func(rec Record) float64 {
		parent := parentDefaultTemporal
		if from, ok := recallField(rec, "from_unit_id").(uuid.UUID); ok {
			if v, ok := scores.score[from.String()]; ok {
				parent = v
			}
		}
		boost := 1.0
		if lt, ok := recallField(rec, "link_type").(string); ok {
			if b, ok := temporalCausalBoost[lt]; ok {
				boost = b
			}
		}
		weight, _ := recallField(rec, "weight").(float64)
		return parent * weight * boost * temporalDecay
	}
	frontier := slices.Clone(scores.ids)
	budgetRemaining := budget - len(entryPoints)
	for iteration := 0; len(frontier) > 0 && budgetRemaining > 0 && iteration < temporalMaxIterations; iteration++ {
		n := min(temporalBatchSize, len(frontier))
		batch := frontier[:n:n]
		frontier = frontier[n:]
		stmt, err := s.TemporalNeighborsSQL(ctx, q, ft, batch)
		if err != nil {
			return nil, err
		}
		neighbors, err := fetchPrepared(ctx, c, stmt)
		if err != nil {
			return nil, err
		}
		var targetIDs []string
		best := map[string]spreadTarget{}
		for _, rec := range neighbors {
			id, ok := recallField(rec, "id").(uuid.UUID)
			if !ok || visited[id.String()] {
				continue
			}
			nid, p := id.String(), propagated(rec)
			incumbent, seen := best[nid]
			if !seen {
				targetIDs = append(targetIDs, nid)
			}
			if !seen || p > incumbent.propagated {
				best[nid] = spreadTarget{rec: rec, propagated: p}
			}
		}
		ranked := make([]spreadTarget, len(targetIDs))
		for i, nid := range targetIDs {
			ranked[i] = best[nid]
			if ranked[i].res, err = retrievalFromRecord(ranked[i].rec); err != nil {
				return nil, err
			}
		}
		slices.SortStableFunc(ranked, func(a, b spreadTarget) int { return recall.CompareTieKey(a.res, b.res) })
		slices.SortStableFunc(ranked, func(a, b spreadTarget) int { return cmp.Compare(b.propagated, a.propagated) })
		for _, target := range ranked {
			res, nid := target.res, target.res.ID
			visited[nid] = true
			budgetRemaining--
			prox := temporalProximity(res, startUS, endUS, spreadNoDateProximity)
			combined := prox
			if target.propagated > prox {
				combined = target.propagated
			}
			res.TemporalScore, res.TemporalProximity = &combined, &prox
			results = append(results, res)
			if budgetRemaining > 0 && combined > temporalContinueAbove {
				scores.set(nid, combined)
				frontier = append(frontier, nid)
			}
			if budgetRemaining <= 0 {
				break
			}
		}
	}
	return results, nil
}

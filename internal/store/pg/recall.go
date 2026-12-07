package pg

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// Statement is one SQL statement with its bind arguments in placeholder order.
type Statement struct {
	SQL  string
	Args []any
}

// GraphSeedLimit caps the dense rows handed to the graph arm as entry points.
const GraphSeedLimit = 20

const recallCols = "id, text, context, event_date, occurred_start, occurred_end, mentioned_at, " +
	"fact_type, document_id, chunk_id, tags, metadata, proof_count"

// RecallFilter is the part of a recall request every arm filters on: tags, tag groups (fuzzy
// leaves already resolved) and the created_after/created_before window on updated_at.
type RecallFilter struct {
	Tags          []string
	TagsMatch     tags.Match
	TagGroups     []tags.Group
	CreatedAfter  *time.Time
	CreatedBefore *time.Time
}

func (f RecallFilter) tagParams() []any {
	if len(f.Tags) == 0 {
		return nil
	}
	return []any{f.Tags}
}

func (f RecallFilter) windowParams() []any {
	var out []any
	if f.CreatedAfter != nil {
		out = append(out, *f.CreatedAfter)
	}
	if f.CreatedBefore != nil {
		out = append(out, *f.CreatedBefore)
	}
	return out
}

// windowClause renders the updated_at bounds from placeholder next on, against alias's column
// ("" for none).
func (f RecallFilter) windowClause(next int, alias string) string {
	col := "updated_at"
	if alias != "" {
		col = alias + ".updated_at"
	}
	var b strings.Builder
	if f.CreatedAfter != nil {
		fmt.Fprintf(&b, " AND %s > $%d", col, next)
		next++
	}
	if f.CreatedBefore != nil {
		fmt.Fprintf(&b, " AND %s < $%d", col, next)
	}
	return b.String()
}

// filterSQL is the tags clause at tagsParam, the groups clause after it and the window after the
// groups, with their bind values in that order.
func (f RecallFilter) filterSQL(tagsParam int, alias string) (tagsClause, groupsClause, window string, args []any, err error) {
	tagsClause, err = tags.WhereClauseSimple(f.Tags, tagsParam, alias, f.TagsMatch)
	if err != nil {
		return "", "", "", nil, err
	}
	groupsStart := tagsParam
	if len(f.Tags) > 0 {
		groupsStart++
	}
	groups, err := tags.GroupsWhereClause(f.TagGroups, groupsStart, alias)
	if err != nil {
		return "", "", "", nil, err
	}
	args = append(append(f.tagParams(), groups.Params...), f.windowParams()...)
	return tagsClause, groups.SQL, f.windowClause(groupsStart+len(groups.Params), strings.TrimSuffix(alias, ".")), args, nil
}

// GraphSeedThreshold is the similarity the dense rows must clear to seed the graph arm, or nil
// when the graph arm is off (graphSeedMin nil) or the semantic floor is above it.
func GraphSeedThreshold(graphSeedMin *float64, semanticMin float64) *float64 {
	if graphSeedMin != nil && semanticMin <= *graphSeedMin {
		return graphSeedMin
	}
	return nil
}

// SemanticFetch is how many rows each semantic arm asks for: the budget, raised to
// GraphSeedLimit when the same rows also seed the graph arm.
func SemanticFetch(limit int, seedThreshold *float64) int {
	if seedThreshold != nil {
		return max(limit, GraphSeedLimit)
	}
	return max(limit, 0)
}

// SemanticBM25Query is the dense + keyword UNION of one recall.
type SemanticBM25Query struct {
	QueryEmbedding string
	BankID         string
	FactTypes      []string
	Limit          int
	RecallFilter
	MinSimilarity float64
	MinKeyword    float64
	SemanticFetch int
	// BM25Text is the tsquery text; the BM25 arms are emitted only when BM25 is set.
	BM25         bool
	BM25Text     string
	BM25Language string
}

// SemanticBM25SQL builds the UNION ALL of one semantic arm per fact type, then one BM25 arm per
// fact type when q.BM25 is set.
func (s *Store) SemanticBM25SQL(ctx context.Context, q SemanticBM25Query) (Statement, error) {
	tagsParam := 3
	if q.BM25 {
		tagsParam = 5
	}
	tagsClause, groupsClause, window, filterArgs, err := q.filterSQL(tagsParam, "")
	if err != nil {
		return Statement{}, err
	}
	table := s.Table(ctx, "memory_units")
	arms := make([]string, 0, 2*len(q.FactTypes))
	for _, ft := range q.FactTypes {
		arms = append(arms, semanticArm(table, ft, q.SemanticFetch, q.MinSimilarity, tagsClause, groupsClause, window))
	}
	args := []any{q.QueryEmbedding, q.BankID}
	if q.BM25 {
		for i, ft := range q.FactTypes {
			arms = append(arms, bm25Arm(table, ft, i, q.BM25Language, q.MinKeyword, tagsClause, groupsClause, window))
		}
		args = append(args, q.Limit, q.BM25Text)
	}
	return Statement{SQL: strings.Join(arms, "\nUNION ALL\n"), Args: append(args, filterArgs...)}, nil
}

func semanticArm(table, factType string, fetch int, minSimilarity float64, tagsClause, groupsClause, extra string) string {
	return "(SELECT " + recallCols + "," +
		"        1 - (embedding <=> $1::vector) AS similarity," +
		"        NULL::float AS bm25_score," +
		"        'semantic' AS source" +
		" FROM " + table +
		" WHERE bank_id = $2" +
		"   AND fact_type = '" + factType + "'" +
		"   AND embedding IS NOT NULL" +
		"   AND (1 - (embedding <=> $1::vector)) >= " + pyfmt.FloatRepr(minSimilarity) +
		"   " + tagsClause +
		"   " + groupsClause +
		"   " + extra +
		" ORDER BY embedding <=> $1::vector" +
		fmt.Sprintf(" LIMIT %d)", fetch)
}

func bm25Arm(table, factType string, index int, language string, minScore float64, tagsClause, groupsClause, extra string) string {
	score := "ts_rank_cd(search_vector, to_tsquery('" + language + "', $4))"
	arm := "(SELECT " + recallCols + "," +
		"        NULL::float AS similarity," +
		"        " + score + " AS bm25_score," +
		"        'bm25' AS source" +
		" FROM " + table +
		" WHERE bank_id = $2" +
		"   AND fact_type = '" + factType + "'" +
		"   AND search_vector @@ to_tsquery('" + language + "', $4)" +
		"   " + tagsClause +
		"   " + groupsClause +
		"   " + extra +
		" ORDER BY " + score + " DESC, id" +
		" LIMIT $3)"
	if minScore <= 0 {
		return arm
	}
	return fmt.Sprintf("(SELECT * FROM %s AS bm25_arm_%d WHERE bm25_score >= %s)", arm, index, pyfmt.FloatRepr(minScore))
}

// fetchRecall runs one recall statement and returns its rows as asyncpg would.
func fetchRecall(ctx context.Context, c *tx.Conn, st Statement) ([]Record, error) {
	rows, err := c.Query(ctx, st.SQL, st.Args...)
	if err != nil {
		return nil, err
	}
	return CollectRecords(rows)
}

func recallField(r Record, name string) any {
	for i, n := range r.names {
		if n == name {
			return r.values[i]
		}
	}
	return nil
}

func recallOptTime(v any) *time.Time {
	if t, ok := v.(time.Time); ok {
		return &t
	}
	return nil
}

func recallOptFloat(v any) *float64 {
	if f, ok := v.(float64); ok {
		return &f
	}
	return nil
}

// retrievalFromRecord is RetrievalResult.from_db_row; metadata arrives as its JSON text.
func retrievalFromRecord(r Record) (*recall.RetrievalResult, error) {
	id, ok := recallField(r, "id").(uuid.UUID)
	if !ok {
		return nil, fmt.Errorf("store/pg: recall row id is %T", recallField(r, "id"))
	}
	text, _ := recallField(r, "text").(string)
	factType, _ := recallField(r, "fact_type").(string)
	out := &recall.RetrievalResult{
		ID:                id.String(),
		Text:              text,
		FactType:          factType,
		Context:           optString(recallField(r, "context")),
		EventDate:         recallOptTime(recallField(r, "event_date")),
		OccurredStart:     recallOptTime(recallField(r, "occurred_start")),
		OccurredEnd:       recallOptTime(recallField(r, "occurred_end")),
		MentionedAt:       recallOptTime(recallField(r, "mentioned_at")),
		DocumentID:        optString(recallField(r, "document_id")),
		ChunkID:           optString(recallField(r, "chunk_id")),
		Similarity:        recallOptFloat(recallField(r, "similarity")),
		BM25Score:         recallOptFloat(recallField(r, "bm25_score")),
		Activation:        recallOptFloat(recallField(r, "activation")),
		TemporalScore:     recallOptFloat(recallField(r, "temporal_score")),
		TemporalProximity: recallOptFloat(recallField(r, "temporal_proximity")),
	}
	if n, ok := recallField(r, "proof_count").(int64); ok {
		out.ProofCount = &n
	}
	if list, ok := recallField(r, "tags").([]any); ok {
		out.Tags = make([]string, len(list))
		for i, t := range list {
			out.Tags[i], _ = t.(string)
		}
	}
	if s, ok := recallField(r, "metadata").(string); ok {
		v, err := pyjson.LoadsString(s)
		if err != nil {
			return nil, fmt.Errorf("store/pg: recall row metadata: %w", err)
		}
		out.Metadata, _ = v.(*pyjson.OrderedMap)
	}
	return out, nil
}

func isoOrEmpty(t *time.Time) string {
	if t == nil {
		return ""
	}
	return pyfmt.Isoformat(*t)
}

// compareContent is the RP-3c tie key: text, fact type, occurred_start, mentioned_at, sorted tags, id.
func compareContent(a, b *recall.RetrievalResult) int {
	return cmp.Or(
		strings.Compare(a.Text, b.Text),
		strings.Compare(a.FactType, b.FactType),
		strings.Compare(isoOrEmpty(a.OccurredStart), isoOrEmpty(b.OccurredStart)),
		strings.Compare(isoOrEmpty(a.MentionedAt), isoOrEmpty(b.MentionedAt)),
		slices.Compare(slices.Sorted(slices.Values(a.Tags)), slices.Sorted(slices.Values(b.Tags))),
		strings.Compare(a.ID, b.ID),
	)
}

// pyHead is xs[:n] with Python's slice bounds.
func pyHead[T any](xs []T, n int) []T {
	if n < 0 {
		n = max(len(xs)+n, 0)
	}
	return xs[:min(n, len(xs))]
}

// semanticBM25 is one fact type's dense and keyword candidates and the graph arm's seeds; Seeds
// is meaningful only when SeedsSet.
type semanticBM25 struct {
	Semantic []*recall.RetrievalResult
	BM25     []*recall.RetrievalResult
	Seeds    []*recall.RetrievalResult
	SeedsSet bool
}

// bm25Text is the tsquery text of tokens: term selection by document frequency when there are
// more than the configured cap (the first ones when the lookup fails), OR-joined.
func (s *Store) bm25Text(ctx context.Context, c *tx.Conn, st *config.StaticConfig, tokens []string) string {
	selected := tokens
	if st.TextSearchExtension == "native" && NeedsTermSelection(tokens, st.Bm25MaxQueryTerms, st.Bm25SelectiveTerms) {
		var rows []TermDF
		if recs, err := fetchRecall(ctx, c, s.TermDFSQL(ctx, tokens, "memory_units", st.TextSearchExtensionNativeLanguage)); err == nil {
			rows = termDFRows(recs)
		} else {
			slog.Debug("BM25 term-df lookup failed; falling back to first-N cap", "error", err)
		}
		selected = SelectSelectiveTokens(tokens, rows, st.Bm25MaxQueryTerms)
	}
	return BM25QueryText(selected, st.Bm25MaxQueryTerms)
}

// searchSemanticBM25 runs the dense + keyword UNION and groups its rows per fact type.
func (s *Store) searchSemanticBM25(ctx context.Context, c *tx.Conn, st *config.StaticConfig, q recall.UnifiedQuery, seedMin *float64) (map[string]*semanticBM25, error) {
	out := make(map[string]*semanticBM25, len(q.FactTypes))
	for _, ft := range q.FactTypes {
		out[ft] = &semanticBM25{}
	}
	tokens := BM25Tokens(q.QueryText, q.EnableTextSearch)
	semMin := st.SemanticMinSimilarity
	if q.MinSemantic != nil {
		semMin = *q.MinSemantic
	}
	bm25Min := st.Bm25MinScore
	if q.MinKeyword != nil {
		bm25Min = *q.MinKeyword
	}
	threshold := GraphSeedThreshold(seedMin, semMin)
	fetch := SemanticFetch(q.Limit, threshold)
	sq := SemanticBM25Query{
		QueryEmbedding: q.QueryEmbedding,
		BankID:         q.BankID,
		FactTypes:      q.FactTypes,
		Limit:          q.Limit,
		RecallFilter:   RecallFilter(q.Filter),
		MinSimilarity:  semMin,
		MinKeyword:     bm25Min,
		SemanticFetch:  fetch,
		BM25:           len(tokens) > 0,
		BM25Language:   st.TextSearchExtensionNativeLanguage,
	}
	if sq.BM25 {
		sq.BM25Text = s.bm25Text(ctx, c, st, tokens)
	}
	stmt, err := s.SemanticBM25SQL(ctx, sq)
	if err != nil {
		return nil, err
	}
	recs, err := fetchRecall(ctx, c, stmt)
	if err != nil {
		return nil, err
	}
	candidates := make(map[string][]*recall.RetrievalResult, len(out))
	for _, r := range recs {
		res, err := retrievalFromRecord(r)
		if err != nil {
			return nil, err
		}
		group := out[res.FactType]
		if group == nil {
			continue
		}
		if recallField(r, "source") == "semantic" {
			if len(candidates[res.FactType]) < fetch {
				candidates[res.FactType] = append(candidates[res.FactType], res)
			}
		} else {
			group.BM25 = append(group.BM25, res)
		}
	}
	for ft, group := range out {
		cands := candidates[ft]
		slices.SortFunc(cands, compareContent)
		slices.SortStableFunc(cands, func(a, b *recall.RetrievalResult) int { return cmp.Compare(*b.Similarity, *a.Similarity) })
		group.Semantic = append(group.Semantic, pyHead(cands, q.Limit)...)
		if threshold == nil {
			continue
		}
		group.SeedsSet = true
		group.Seeds = []*recall.RetrievalResult{}
		for _, cand := range cands {
			if cand.Similarity != nil && *cand.Similarity >= *threshold {
				group.Seeds = append(group.Seeds, cand)
			}
		}
		group.Seeds = pyHead(group.Seeds, GraphSeedLimit)
	}
	return out, nil
}

// RecallUnified runs every recall arm: the dense + keyword UNION and then the temporal arm on one
// connection, released before the graph arm runs once per fact type, in parallel, on conns.
func (s *Store) RecallUnified(ctx context.Context, conns recall.Conns, st *config.StaticConfig, q recall.UnifiedQuery, graph recall.GraphRetriever) (map[string]*recall.Arms, error) {
	var seedMin *float64
	if q.EnableGraph {
		if graph == nil {
			return nil, errors.New("store/pg: graph arm on without a graph retriever")
		}
		seedMin = &st.GraphSeedMinSimilarity
	}
	sem, temporalByType, err := s.denseAndTemporal(ctx, conns, st, q, seedMin)
	if err != nil {
		return nil, err
	}
	graphByType := make(map[string][]*recall.RetrievalResult, len(q.FactTypes))
	if q.EnableGraph {
		lists := make([][]*recall.RetrievalResult, len(q.FactTypes))
		errs := make([]error, len(q.FactTypes))
		var wg sync.WaitGroup
		for i, ft := range q.FactTypes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				seeds := sem[ft]
				lists[i], errs[i] = graph.Retrieve(ctx, conns, recall.GraphQuery{
					QueryEmbedding:   q.QueryEmbedding,
					QueryText:        q.QueryText,
					BankID:           q.BankID,
					FactType:         ft,
					Budget:           q.Limit,
					Filter:           q.Filter,
					Seeds:            seeds.Seeds,
					SeedsPreselected: seeds.SeedsSet,
				})
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
		for i, ft := range q.FactTypes {
			graphByType[ft] = lists[i]
		}
	}
	out := make(map[string]*recall.Arms, len(q.FactTypes))
	for _, ft := range q.FactTypes {
		out[ft] = &recall.Arms{
			Semantic: sem[ft].Semantic,
			BM25:     sem[ft].BM25,
			Graph:    graphByType[ft],
			Temporal: temporalByType[ft],
		}
	}
	return out, nil
}

func (s *Store) denseAndTemporal(ctx context.Context, conns recall.Conns, st *config.StaticConfig, q recall.UnifiedQuery, seedMin *float64) (map[string]*semanticBM25, map[string][]*recall.RetrievalResult, error) {
	c, release, err := conns.Acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	sem, err := s.searchSemanticBM25(ctx, c, st, q, seedMin)
	if err != nil {
		return nil, nil, err
	}
	if q.TemporalWindow == nil {
		return sem, nil, nil
	}
	temporalByType, err := s.searchTemporal(ctx, c, TemporalQuery{
		QueryEmbedding: q.QueryEmbedding,
		BankID:         q.BankID,
		FactTypes:      q.FactTypes,
		Start:          q.TemporalWindow.Start,
		End:            q.TemporalWindow.End,
		Threshold:      q.TemporalSemanticThreshold,
		RecallFilter:   RecallFilter(q.Filter),
	}, q.Limit)
	if err != nil {
		return nil, nil, err
	}
	return sem, temporalByType, nil
}

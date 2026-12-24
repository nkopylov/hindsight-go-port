package pg

// Prototype (perf/radical): the dense arm of each fact type and the BM25 arms run as separate
// statements at the same time, and a fact type's graph arm starts as soon as its own dense rows
// are there. Switched on with RAD_SPLIT=1.

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

var radSplit = true

var radParam = regexp.MustCompile(`\$(\d+)`)

func (s *Store) recallSplit(ctx context.Context, conns recall.Conns, st *config.StaticConfig, q recall.UnifiedQuery, graph recall.GraphRetriever, seedMin *float64) (map[string]*recall.Arms, error) {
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
	n := len(q.FactTypes)
	out := make(map[string]*recall.Arms, n)
	arms := make([]*recall.Arms, n)
	errs := make([]error, n+2)
	var wg sync.WaitGroup
	for i, ft := range q.FactTypes {
		arms[i] = &recall.Arms{}
		out[ft] = arms[i]
		wg.Go(func() {
			sq := SemanticBM25Query{QueryEmbedding: q.QueryEmbedding, BankID: q.BankID, FactTypes: []string{ft}, Limit: q.Limit,
				RecallFilter: RecallFilter(q.Filter), MinSimilarity: semMin, SemanticFetch: fetch}
			stmt, err := s.SemanticBM25SQL(ctx, sq)
			if err != nil {
				errs[i] = err
				return
			}
			c, release, err := conns.Acquire(ctx)
			if err != nil {
				errs[i] = err
				return
			}
			recs, err := fetchRecall(ctx, c, stmt)
			release()
			if err != nil {
				errs[i] = err
				return
			}
			var cands []*recall.RetrievalResult
			for _, r := range recs {
				res, err := retrievalFromRecord(r)
				if err != nil {
					errs[i] = err
					return
				}
				if len(cands) < fetch {
					cands = append(cands, res)
				}
			}
			slices.SortStableFunc(cands, recall.CompareTieKey)
			slices.SortStableFunc(cands, func(a, b *recall.RetrievalResult) int { return cmp.Compare(*b.Similarity, *a.Similarity) })
			arms[i].Semantic = append(arms[i].Semantic, pyHead(cands, q.Limit)...)
			if !q.EnableGraph {
				return
			}
			gq := recall.GraphQuery{QueryEmbedding: q.QueryEmbedding, QueryText: q.QueryText, BankID: q.BankID, FactType: ft,
				Budget: q.Limit, Filter: q.Filter}
			if threshold != nil {
				gq.SeedsPreselected = true
				gq.Seeds = []*recall.RetrievalResult{}
				for _, cand := range cands {
					if cand.Similarity != nil && *cand.Similarity >= *threshold {
						gq.Seeds = append(gq.Seeds, cand)
					}
				}
				gq.Seeds = pyHead(gq.Seeds, GraphSeedLimit)
			}
			arms[i].Graph, errs[i] = graph.Retrieve(ctx, conns, gq)
		})
	}
	bm25 := make(map[string][]*recall.RetrievalResult, n)
	if len(tokens) > 0 {
		wg.Go(func() {
			tagsClause, groupsClause, window, filterArgs, err := RecallFilter(q.Filter).filterSQL(5, "")
			if err != nil {
				errs[n] = err
				return
			}
			c, release, err := conns.Acquire(ctx)
			if err != nil {
				errs[n] = err
				return
			}
			defer release()
			text := s.bm25Text(ctx, c, st, tokens)
			table := s.Table(ctx, "memory_units")
			parts := make([]string, n)
			for i, ft := range q.FactTypes {
				parts[i] = bm25Arm(table, ft, i, st.TextSearchExtensionNativeLanguage, bm25Min, tagsClause, groupsClause, window)
			}
			sql := radParam.ReplaceAllStringFunc(strings.Join(parts, "\nUNION ALL\n"), func(m string) string {
				k, _ := strconv.Atoi(m[1:])
				return "$" + strconv.Itoa(k-1)
			})
			recs, err := fetchRecall(ctx, c, Statement{SQL: sql, Args: append([]any{q.BankID, q.Limit, text}, filterArgs...)})
			if err != nil {
				errs[n] = err
				return
			}
			for _, r := range recs {
				res, err := retrievalFromRecord(r)
				if err != nil {
					errs[n] = err
					return
				}
				bm25[res.FactType] = append(bm25[res.FactType], res)
			}
		})
	}
	var temporalByType map[string][]*recall.RetrievalResult
	if q.WindowFuture != nil {
		wg.Go(func() {
			tq := q
			if tq.TemporalWindow = q.WindowFuture(); tq.TemporalWindow != nil {
				temporalByType, errs[n+1] = s.temporal(ctx, conns, tq)
			}
		})
	} else if q.TemporalWindow != nil {
		wg.Go(func() { temporalByType, errs[n+1] = s.temporal(ctx, conns, q) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	for i, ft := range q.FactTypes {
		arms[i].BM25 = bm25[ft]
		arms[i].Temporal = temporalByType[ft]
	}
	return out, nil
}

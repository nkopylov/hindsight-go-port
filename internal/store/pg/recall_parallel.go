package pg

import (
	"context"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

func distinct(xs []string) bool {
	for i, x := range xs {
		if slices.Contains(xs[:i], x) {
			return false
		}
	}
	return true
}

// recallParallel gives the results of RecallUnified's UNION from statements that run at the same time: one dense
// statement per fact type, followed by its graph arm, one for the keyword arms, and the temporal arm.
func (s *Store) recallParallel(ctx context.Context, conns recall.Conns, st *config.StaticConfig, q recall.UnifiedQuery, graph recall.GraphRetriever, seedMin *float64) (map[string]*recall.Arms, error) {
	semMin, bm25Min := minScores(st, q)
	threshold := GraphSeedThreshold(seedMin, semMin)
	arms := make([]recall.Arms, len(q.FactTypes))
	var bm25, temporalByType map[string][]*recall.RetrievalResult
	var g errgroup.Group
	for i, ft := range q.FactTypes {
		g.Go(func() error {
			dense, err := s.denseOf(ctx, conns, q, ft, semMin, threshold)
			if err != nil {
				return err
			}
			arms[i].Semantic = dense.Semantic
			if q.EnableGraph {
				arms[i].Graph, err = graph.Retrieve(ctx, conns, graphQuery(q, ft, dense))
			}
			return err
		})
	}
	if tokens := BM25Tokens(q.QueryText, q.EnableTextSearch); len(tokens) > 0 {
		g.Go(func() (err error) {
			bm25, err = s.keyword(ctx, conns, st, q, tokens, bm25Min)
			return err
		})
	}
	g.Go(func() (err error) {
		q := q // the other arms read theirs meanwhile
		if q.LateWindow != nil {
			q.TemporalWindow = q.LateWindow()
		}
		if q.TemporalWindow != nil {
			temporalByType, err = s.temporal(ctx, conns, q)
		}
		return err
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	out := make(map[string]*recall.Arms, len(q.FactTypes))
	for i, ft := range q.FactTypes {
		arms[i].BM25, arms[i].Temporal = bm25[ft], temporalByType[ft]
		out[ft] = &arms[i]
	}
	return out, nil
}

func (s *Store) denseOf(ctx context.Context, conns recall.Conns, q recall.UnifiedQuery, factType string, minSimilarity float64, threshold *float64) (*semanticBM25, error) {
	stmt, err := s.SemanticBM25SQL(ctx, SemanticBM25Query{
		QueryEmbedding: q.QueryEmbedding, BankID: q.BankID, FactTypes: []string{factType}, Limit: q.Limit,
		RecallFilter: RecallFilter(q.Filter), MinSimilarity: minSimilarity, SemanticFetch: SemanticFetch(q.Limit, threshold),
	})
	if err != nil {
		return nil, err
	}
	c, release, err := conns.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	recs, err := fetchRecall(ctx, c, stmt)
	release()
	if err != nil {
		return nil, err
	}
	cands := make([]*recall.RetrievalResult, len(recs))
	for i, r := range recs {
		if cands[i], err = retrievalFromRecord(r); err != nil {
			return nil, err
		}
	}
	out := &semanticBM25{}
	out.setDense(cands, q.Limit, threshold)
	return out, nil
}

// keyword runs the keyword arm of every fact type as one statement.
func (s *Store) keyword(ctx context.Context, conns recall.Conns, st *config.StaticConfig, q recall.UnifiedQuery, tokens []string, minScore float64) (map[string][]*recall.RetrievalResult, error) {
	tagsClause, groupsClause, window, filterArgs, err := RecallFilter(q.Filter).filterSQL(4, "")
	if err != nil {
		return nil, err
	}
	table := s.Table(ctx, "memory_units")
	arms := make([]string, len(q.FactTypes))
	for i, ft := range q.FactTypes {
		arms[i] = bm25Arm(table, ft, i, 1, st.TextSearchExtensionNativeLanguage, minScore, tagsClause, groupsClause, window)
	}
	c, release, err := conns.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	args := append([]any{q.BankID, q.Limit, s.bm25Text(ctx, c, st, tokens)}, filterArgs...)
	recs, err := fetchPrepared(ctx, c, Statement{SQL: strings.Join(arms, "\nUNION ALL\n"), Args: args})
	if err != nil {
		return nil, err
	}
	out := make(map[string][]*recall.RetrievalResult, len(q.FactTypes))
	for _, r := range recs {
		res, err := retrievalFromRecord(r)
		if err != nil {
			return nil, err
		}
		out[res.FactType] = append(out[res.FactType], res)
	}
	return out, nil
}

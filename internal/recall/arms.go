package recall

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

// DefaultConnectionBudget is the connection cap of an operation whose budget is 0.
const DefaultConnectionBudget = 4

// Filter is the part of a recall every arm filters on: tags, tag groups (fuzzy leaves already
// resolved) and the created_after/created_before window on updated_at.
type Filter struct {
	Tags          []string
	TagsMatch     tags.Match
	TagGroups     []tags.Group
	CreatedAfter  *time.Time
	CreatedBefore *time.Time
}

// UnifiedQuery is one recall's input to the store: every arm for every fact type.
type UnifiedQuery struct {
	BankID         string
	FactTypes      []string
	QueryEmbedding string
	QueryText      string
	Limit          int
	// TemporalWindow is the temporal arm's window; nil runs no temporal arm.
	TemporalWindow *temporal.Window
	// LateWindow, when set, waits for the window and replaces TemporalWindow.
	LateWindow                func() *temporal.Window
	TemporalSemanticThreshold float64
	Filter
	MinSemantic      *float64
	MinKeyword       *float64
	EnableTextSearch bool
	EnableGraph      bool
	// Parallel runs the arms as statements of their own at the same time: sooner done, but more work for Postgres.
	Parallel bool
}

// Arms is one fact type's unfused candidate lists.
type Arms struct {
	Semantic []*RetrievalResult
	BM25     []*RetrievalResult
	Graph    []*RetrievalResult
	Temporal []*RetrievalResult
}

// Conns hands out connections; release returns one.
type Conns interface {
	Acquire(ctx context.Context) (c *tx.Conn, release func(), err error)
}

// GraphQuery is the graph arm's input for one fact type. Seeds holds the dense rows that seed it
// when SeedsPreselected is set; otherwise the arm finds its own seeds.
type GraphQuery struct {
	QueryEmbedding string
	QueryText      string
	BankID         string
	FactType       string
	Budget         int
	Filter
	Seeds            []*RetrievalResult
	SeedsPreselected bool
}

// GraphRetriever is the graph arm.
type GraphRetriever interface {
	Retrieve(ctx context.Context, conns Conns, q GraphQuery) ([]*RetrievalResult, error)
}

// Memories is the store's recall: every arm for every fact type, keyed by fact type.
type Memories interface {
	RecallUnified(ctx context.Context, conns Conns, st *config.StaticConfig, q UnifiedQuery, graph GraphRetriever) (map[string]*Arms, error)
}

// ConnectionBudget is the connection cap of one recall: the request's when set, else the
// configured one; 0 means DefaultConnectionBudget.
func ConnectionBudget(request *int, configured int) int {
	n := configured
	if request != nil {
		n = *request
	}
	if n == 0 {
		return DefaultConnectionBudget
	}
	return n
}

// BudgetedPool lets at most n connections of one operation be out of the pool at once.
type BudgetedPool struct {
	pool  *pool.Pool
	slots chan struct{}
}

func NewBudgetedPool(p *pool.Pool, n int) *BudgetedPool {
	return &BudgetedPool{pool: p, slots: make(chan struct{}, n)}
}

// Acquire waits for a free slot and a connection, retrying retryable acquire errors.
func (b *BudgetedPool) Acquire(ctx context.Context) (*tx.Conn, func(), error) {
	var c *pool.Conn
	err := pool.Retry(ctx, pool.DefaultMaxRetries, func(ctx context.Context) error {
		select {
		case b.slots <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		var err error
		if c, err = b.pool.Acquire(ctx); err != nil {
			<-b.slots
		}
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return c.Conn, func() {
		c.Release()
		<-b.slots
	}, nil
}

// CombinedArms is every fact type's candidates per arm, concatenated in request order and sorted
// by the arm's score. Temporal is nil when no fact type had temporal candidates.
type CombinedArms struct {
	Semantic []*RetrievalResult
	BM25     []*RetrievalResult
	Graph    []*RetrievalResult
	Temporal []*RetrievalResult
	// ByType is each fact type's own candidates, before they were combined.
	ByType map[string]*Arms
}

func scoreOrZero(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func sortDesc(rs []*RetrievalResult, score func(*RetrievalResult) *float64) {
	slices.SortStableFunc(rs, func(a, b *RetrievalResult) int {
		return cmp.Compare(scoreOrZero(score(b)), scoreOrZero(score(a)))
	})
}

// CombineArms concatenates the arms of factTypes in that order (a repeated type contributes
// again) and stable-sorts each arm by its score, descending.
func CombineArms(factTypes []string, byType map[string]*Arms) CombinedArms {
	out := CombinedArms{ByType: byType}
	for _, ft := range factTypes {
		a := byType[ft]
		if a == nil {
			continue
		}
		out.Semantic = append(out.Semantic, a.Semantic...)
		out.BM25 = append(out.BM25, a.BM25...)
		out.Graph = append(out.Graph, a.Graph...)
		out.Temporal = append(out.Temporal, a.Temporal...)
	}
	sortDesc(out.Semantic, func(r *RetrievalResult) *float64 { return r.Similarity })
	sortDesc(out.BM25, func(r *RetrievalResult) *float64 { return r.BM25Score })
	sortDesc(out.Graph, func(r *RetrievalResult) *float64 { return r.Activation })
	if len(out.Temporal) == 0 {
		out.Temporal = nil
	}
	sortDesc(out.Temporal, func(r *RetrievalResult) *float64 { return r.TemporalScore })
	return out
}

// quietConns is how many connections of the pool must be in use for a recall to keep to the UNION. Parallel
// arms make a lone recall a third faster, but under load they only take processor time from the others.
const quietConns = 2

// RetrieveAll runs every arm for every fact type on p under a cap of budget connections and
// combines the results.
func RetrieveAll(ctx context.Context, m Memories, p *pool.Pool, budget int, st *config.StaticConfig, q UnifiedQuery, graph GraphRetriever) (CombinedArms, error) {
	q.TemporalSemanticThreshold = st.TemporalSemanticMinSimilarity
	q.Parallel = budget >= DefaultConnectionBudget && p != nil && p.Stat().AcquiredConns() < quietConns
	byType, err := m.RecallUnified(ctx, NewBudgetedPool(p, budget), st, q, graph)
	if err != nil {
		return CombinedArms{}, err
	}
	return CombineArms(q.FactTypes, byType), nil
}

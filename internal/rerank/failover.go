package rerank

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// cooldown is how long a member that failed is tried after the healthy ones.
const cooldown = 30 * time.Second

type recallIDKey struct{}

// WithRecallID binds the id the recall's log lines carry, for the failover warnings.
func WithRecallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, recallIDKey{}, id)
}

func recallID(ctx context.Context) string {
	if id, _ := ctx.Value(recallIDKey{}).(string); id != "" {
		return id
	}
	return "-"
}

// Failover tries its members in order and answers with the first usable scores. A member that
// fails is tried last until its cooldown is over.
type Failover struct {
	Members []Model

	now    func() time.Time
	mu     sync.Mutex
	active int
	until  []time.Time // end of each member's cooldown
}

// ProviderName is the member that served the last request, the primary before any.
func (f *Failover) ProviderName() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Members[f.active].ProviderName()
}

func (f *Failover) order() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	var healthy, benched []int
	for i := range f.Members {
		if f.until[i].After(now) {
			benched = append(benched, i)
		} else {
			healthy = append(healthy, i)
		}
	}
	return append(healthy, benched...)
}

// Predict returns the last member's error when every member fails.
func (f *Failover) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
	order := f.order()
	var last error
	for pos, i := range order {
		m := f.Members[i]
		var scores []float64
		err := initMember(ctx, m)
		if err == nil {
			scores, err = m.Predict(ctx, pairs)
		}
		if err == nil && len(scores) != len(pairs) {
			err = fmt.Errorf("returned %d scores for %d pairs", len(scores), len(pairs))
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			last = err
			f.mu.Lock()
			f.until[i] = f.now().Add(cooldown)
			f.mu.Unlock()
			next := "; no members left"
			if left := len(order) - pos - 1; left > 0 {
				next = fmt.Sprintf("; trying next member (%d left)", left)
			}
			slog.Warn(fmt.Sprintf("[RECALL %s] Reranker member %d (%s) failed: %s%s", recallID(ctx), i, m.ProviderName(), err, next))
			continue
		}
		f.mu.Lock()
		f.until[i] = time.Time{}
		moved := f.active != i
		f.active = i
		f.mu.Unlock()
		if moved {
			slog.Info(fmt.Sprintf("Reranker: now serving from member %d (%s)", i, m.ProviderName()))
		}
		SetServedProvider(ctx, m.ProviderName())
		return scores, nil
	}
	return nil, last
}

// initMember initializes a member that is not ready yet, outside its traced call.
func initMember(ctx context.Context, m Model) error {
	if mm, ok := m.(*Member); ok {
		if in, ok := mm.Model.(initializer); ok {
			return in.Initialize(ctx)
		}
	}
	return nil
}

package refresh

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// gateSlots is how many questions one refresh keeps in flight: the model's own limit is shared with the whole process.
const gateSlots = 8

// Gate picks the new memories that could change a page, in place of a reflect run over them.
type Gate struct {
	Model interface {
		CouldChangePage(ctx context.Context, topic, page, memory string) (bool, error)
	}
	// MaxMemories is the most new memories it is asked about; with more the refresh reflects.
	MaxMemories int
	// Directives are the bank's directives in the query's scope.
	Directives func(ctx context.Context, p Params, q NewestQuery) ([]reflect.Directive, error)
}

// gated is what the gate kept: listed counts the new memories per fact type, basedOn holds the kept ones and, beside
// any, the directives.
type gated struct {
	listed, basedOn *pyjson.OrderedMap
	kept            int64
}

// gateDelta is nil when the gate does not apply, or when the model fails before it answers anything: the refresh then
// reflects.
func gateDelta(ctx context.Context, deps Deps, p Params, topic, page string, q NewestQuery) (*gated, error) {
	g := deps.Gate
	if g == nil {
		return nil, nil
	}
	cfg, err := deps.BankConfig(ctx, p.BankID)
	if err != nil || !cfg.GateDelta {
		return nil, err
	}
	memories, err := deps.Store.MemoriesUpdatedBetween(ctx, p.BankID, q, g.MaxMemories+1)
	if err != nil || len(memories) > g.MaxMemories {
		return nil, err
	}
	keep, err := g.ask(ctx, topic, page, memories)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		slog.WarnContext(ctx, "[MENTAL_MODELS] Delta gate failed ("+typeAndMessage(err)+"); searching instead")
		return nil, nil
	}
	out := &gated{listed: pyjson.NewOrderedMap(), basedOn: pyjson.NewOrderedMap()}
	for i, m := range memories {
		n, _ := out.listed.Get(m.FactType)
		seen, _ := n.(int64)
		out.listed.Set(m.FactType, seen+1)
		if keep[i] {
			out.kept++
			out.basedOn.Set(m.FactType, append(listOf(out.basedOn, m.FactType), factEntry(reflect.Fact{ID: m.UnitID, Text: m.Text,
				Context: m.Context, OccurredStart: isoTime(m.OccurredStart), OccurredEnd: isoTime(m.OccurredEnd), MentionedAt: isoTime(m.MentionedAt)}, m.FactType)))
		}
	}
	if out.kept == 0 {
		return out, nil
	}
	directives, err := g.Directives(ctx, p, q)
	if err != nil {
		return nil, err
	}
	for _, d := range directives {
		out.basedOn.Set("directives", append(listOf(out.basedOn, "directives"), factEntry(reflect.Fact{ID: d.ID, Text: d.Content}, "directives")))
	}
	return out, nil
}

// ask is the model's verdict per memory. A question that fails once others were answered keeps its memory; before that
// the model counts as down.
func (g *Gate) ask(ctx context.Context, topic, page string, memories []pgstore.StoredMemory) ([]bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	keep := make([]bool, len(memories))
	slots := make(chan struct{}, gateSlots)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var down error
	answered, failed := false, 0
	for i, m := range memories {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			yes, err := g.Model.CouldChangePage(ctx, topic, page, m.Text)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				answered, keep[i] = true, yes
			case answered:
				failed++
				keep[i] = true
			case down == nil:
				down = err
				cancel()
			}
		})
	}
	wg.Wait()
	if down == nil && failed > 0 {
		slog.WarnContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Delta gate: %d of %d questions failed; kept their memories", failed, len(memories)))
	}
	return keep, down
}

func isoTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := pyfmt.Isoformat(t.UTC())
	return &s
}

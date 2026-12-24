package apiserver

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/metrics/backlog"
	storepg "github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// measureEngine puts the pool of eng and, when it is on, the backlog into reg; the returned call stops the counting.
func measureEngine(ctx context.Context, eng *engine.Engine, reg *metrics.Registry) (stop func()) {
	reg.SetPool(func() metrics.PoolStat {
		s := eng.Pool.Stat()
		return metrics.PoolStat{Size: int(s.TotalConns()), Idle: int(s.IdleConns()), Min: eng.Pool.MinSize(), Max: int(s.MaxConns())}
	})
	if !eng.Config.Static.MetricsBacklogEnabled {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		backlog.Run(ctx, eng.Pool, storepg.New(eng.Names), reg)
	}()
	return func() {
		cancel()
		<-done
	}
}

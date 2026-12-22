package metrics

import (
	"context"
	"os"
	"runtime"
	rtmetrics "runtime/metrics"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// PoolStat is the state of the connection pool.
type PoolStat struct{ Size, Idle, Min, Max int }

// SetPool gives the pool gauges their source; without one only the waiting gauge is left out with them.
func (r *Registry) SetPool(stat func() PoolStat) { r.pool.Store(&stat) }

// BeginAcquire counts a caller waiting for a connection until EndAcquire.
func (r *Registry) BeginAcquire() {
	if r != nil {
		r.acquiring.Add(1)
	}
}

// EndAcquire ends the wait of BeginAcquire; only a wait that got its connection is recorded.
func (r *Registry) EndAcquire(ctx context.Context, wait time.Duration, ok bool) {
	if r == nil {
		return
	}
	r.acquiring.Add(-1)
	if ok {
		r.acquireWait.Observe(wait.Seconds())
		AddRetainPhase(ctx, "pg.acquire", wait)
	}
}

// OperationCount is the unfinished operations of one type and status; BankID is "" unless counted per bank.
type OperationCount struct {
	Schema, Type, Status, BankID string
	N                            int
}

// MemoryCount is the memories of one schema, or of one of its banks.
type MemoryCount struct {
	Schema, BankID string
	N              int
}

// Backlog is one count of the work that waits.
type Backlog struct {
	Operations         []OperationCount
	Unconsolidated     []MemoryCount
	FailedConsolidated []MemoryCount
}

// PerBank reports whether the backlog is counted per bank.
func (r *Registry) PerBank() bool { return r.o.IncludeBankID }

// SetBacklog replaces the backlog gauges.
func (r *Registry) SetBacklog(b Backlog) { r.backlog.Store(&b) }

type gauges struct {
	r                                  *Registry
	size, idle, minSize, maxSize, wait *prometheus.Desc
	operations, backlog, failed        *prometheus.Desc
}

func newGauges(r *Registry) *gauges {
	bank := func(labels ...string) []string {
		if r.o.IncludeBankID {
			labels = append(labels, "bank_id")
		}
		return labels
	}
	desc := func(name, help string, labels ...string) *prometheus.Desc {
		return prometheus.NewDesc(name, help, labels, nil)
	}
	return &gauges{r: r,
		size:    desc("hindsight_db_pool_size", "Current number of connections in the pool"),
		idle:    desc("hindsight_db_pool_idle", "Number of idle connections in the pool"),
		minSize: desc("hindsight_db_pool_min", "Minimum pool size"),
		maxSize: desc("hindsight_db_pool_max", "Maximum pool size"),
		wait:    desc("hindsight_db_pool_waiting", "Callers currently blocked waiting to acquire a pooled connection"),
		operations: desc("hindsight_async_operations", "Async operations in a non-terminal state, by operation_type and status "+
			"(pending=queued backlog, processing=in-flight, failed=stranded)", bank("tenant", "operation_type", "status")...),
		backlog: desc("hindsight_consolidation_backlog", "Source memories (experience/world) still queued for consolidation into "+
			"observations; excludes permanently failed ones, which are in hindsight.consolidation.failed", bank("tenant")...),
		failed: desc("hindsight_consolidation_failed", "Source memories whose consolidation permanently failed "+
			"(recoverable via the consolidation recovery endpoint)", bank("tenant")...),
	}
}

func (g *gauges) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{g.size, g.idle, g.minSize, g.maxSize, g.wait, g.operations, g.backlog, g.failed} {
		ch <- d
	}
}

func (g *gauges) Collect(ch chan<- prometheus.Metric) {
	send := func(d *prometheus.Desc, v int, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, float64(v), labels...)
	}
	if stat := g.r.pool.Load(); stat != nil {
		s := (*stat)()
		send(g.size, s.Size)
		send(g.idle, s.Idle)
		send(g.minSize, s.Min)
		send(g.maxSize, s.Max)
		send(g.wait, int(g.r.acquiring.Load()))
	}
	b := g.r.backlog.Load()
	if b == nil {
		return
	}
	bank := func(id string, labels ...string) []string {
		if g.r.o.IncludeBankID {
			labels = append(labels, id)
		}
		return labels
	}
	for _, c := range b.Operations {
		send(g.operations, c.N, bank(c.BankID, c.Schema, c.Type, c.Status)...)
	}
	for _, c := range b.Unconsolidated {
		send(g.backlog, c.N, bank(c.BankID, c.Schema)...)
	}
	for _, c := range b.FailedConsolidated {
		send(g.failed, c.N, bank(c.BankID, c.Schema)...)
	}
}

// process is the process gauges, read at each scrape.
type process struct{ cpu, memory, fds, fdLimit, threads *prometheus.Desc }

func newProcess() *process {
	desc := func(name, help string, labels ...string) *prometheus.Desc {
		return prometheus.NewDesc(name, help, labels, nil)
	}
	const fds, fdsHelp = "hindsight_process_open_fds", "Number of open file descriptors"
	return &process{
		cpu:     desc("hindsight_process_cpu_seconds", "Process CPU time in seconds", "type"),
		memory:  desc("hindsight_process_memory_bytes", "Process memory usage in bytes", "type"),
		fds:     desc(fds, fdsHelp),
		fdLimit: desc(fds, fdsHelp, "limit"),
		threads: desc("hindsight_process_threads", "Number of active threads"),
	}
}

func (p *process) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{p.cpu, p.memory, p.openFDs(), p.threads} {
		ch <- d
	}
}

func (p *process) openFDs() *prometheus.Desc {
	if runtime.GOOS == "linux" {
		return p.fds
	}
	return p.fdLimit
}

func (p *process) Collect(ch chan<- prometheus.Metric) {
	send := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err == nil {
		rss := ru.Maxrss
		if runtime.GOOS == "linux" {
			rss *= 1024
		}
		send(p.cpu, seconds(ru.Utime), "user")
		send(p.cpu, seconds(ru.Stime), "system")
		send(p.memory, float64(rss), "rss_max")
	}
	if runtime.GOOS == "linux" {
		if fds, err := os.ReadDir("/proc/self/fd"); err == nil {
			send(p.fds, float64(len(fds)))
		}
	} else {
		var lim syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err == nil {
			send(p.fdLimit, float64(lim.Cur), "soft")
		}
	}
	threads := []rtmetrics.Sample{{Name: "/sched/threads/total:threads"}}
	rtmetrics.Read(threads)
	send(p.threads, float64(threads[0].Value.Uint64()))
}

func seconds(t syscall.Timeval) float64 { return time.Duration(t.Nano()).Seconds() }

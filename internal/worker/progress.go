package worker

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

const progressLogInterval = 30 * time.Second

// activeTask is one task in flight, in claim order.
type activeTask struct {
	id, opType, bankID, schema string
}

func (p *Poller) addActive(t *Task, opType string) {
	p.mu.Lock()
	p.active = append(p.active, activeTask{id: t.OperationID, opType: opType, bankID: t.BankID, schema: t.Schema})
	p.mu.Unlock()
}

func (p *Poller) removeActive(id string) {
	p.mu.Lock()
	p.active = slices.DeleteFunc(p.active, func(a activeTask) bool { return a.id == id })
	p.mu.Unlock()
}

type pendingBucket struct{ total, payloadNull, retryBlocked, assigned int64 }

// logProgressIfDue logs the [WORKER_STATS] line, and [PENDING_BREAKDOWN] when rows are pending,
// at most once per progress interval; a failure is logged at debug level only.
func (p *Poller) logProgressIfDue(ctx context.Context) {
	now := clock.MonoNow()
	p.mu.Lock()
	if !p.lastProgress.IsZero() && now.Sub(p.lastProgress) < progressLogInterval {
		p.mu.Unlock()
		return
	}
	p.lastProgress = now
	inFlight := p.inFlight
	byType := make(map[string]int, len(p.byType))
	for k, v := range p.byType {
		byType[k] = v
	}
	active := slices.Clone(p.active)
	p.mu.Unlock()
	if err := p.logProgress(ctx, inFlight, byType, active); err != nil {
		slog.DebugContext(ctx, fmt.Sprintf("Failed to log progress stats: %v", err))
	}
}

func (p *Poller) logProgress(ctx context.Context, inFlight int, byType map[string]int, active []activeTask) error {
	inReserved := 0
	var reservedParts []string
	for _, r := range p.Reservations {
		n := byType[r.Type]
		inReserved += min(r.Limit, n)
		reservedParts = append(reservedParts, fmt.Sprintf("%s=%d/%d(avail=%d)", r.Type, n, r.Limit, max(0, r.Limit-n)))
	}
	sharedSize := p.sharedPool()
	inShared := max(0, inFlight-inReserved)
	reservedStr := "none"
	if len(reservedParts) > 0 {
		reservedStr = strings.Join(reservedParts, ", ")
	}

	type group struct{ op, bank string }
	var order []group
	counts := map[group]int{}
	for _, a := range active {
		g := group{a.opType, a.bankID}
		if counts[g] == 0 {
			order = append(order, g)
		}
		counts[g]++
	}
	processing := make([]string, len(order))
	for i, g := range order {
		processing[i] = fmt.Sprintf("%s:%s(%d)", g.op, g.bank, counts[g])
	}
	processingStr := "none"
	if len(processing) > 0 {
		processingStr = strings.Join(processing[:min(10, len(processing))], ", ")
		if len(processing) > 10 {
			processingStr += fmt.Sprintf(" +%d more", len(processing)-10)
		}
	}

	c, err := p.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	schemas := p.schemas()
	queried, err := p.scanActive(ctx, c.Conn, schemas)
	if err != nil {
		return err
	}
	for _, a := range active {
		queried[a.schema] = true
	}
	names := slices.Sorted(maps.Keys(queried))
	var globalPending int64
	breakdown := map[string]*pendingBucket{}
	workers := map[string]int64{}
	var workerOrder []string
	for _, schema := range names {
		table := table(schema)
		if rows, err := c.Query(ctx, `
                            SELECT
                                operation_type,
                                COUNT(*) AS total,
                                SUM(CASE WHEN task_payload IS NULL THEN 1 ELSE 0 END) AS payload_null,
                                SUM(CASE WHEN next_retry_at IS NOT NULL AND next_retry_at > now()
                                    THEN 1 ELSE 0 END) AS retry_blocked,
                                SUM(CASE WHEN worker_id IS NOT NULL THEN 1 ELSE 0 END) AS assigned
                            FROM `+table+`
                            WHERE status = 'pending'
                            GROUP BY operation_type
                            `); err == nil {
			for rows.Next() {
				var opType *string
				var b pendingBucket
				if err := rows.Scan(&opType, &b.total, &b.payloadNull, &b.retryBlocked, &b.assigned); err != nil {
					break
				}
				key := "unknown"
				if opType != nil && *opType != "" {
					key = *opType
				}
				acc := breakdown[key]
				if acc == nil {
					acc = &pendingBucket{}
					breakdown[key] = acc
				}
				acc.total += b.total
				acc.payloadNull += b.payloadNull
				acc.retryBlocked += b.retryBlocked
				acc.assigned += b.assigned
				globalPending += b.total
			}
			rows.Close()
		}
		if rows, err := c.Query(ctx, `
                            SELECT worker_id, COUNT(*) as count
                            FROM `+table+`
                            WHERE status = 'processing'
                            GROUP BY worker_id
                            `); err == nil {
			for rows.Next() {
				var id *string
				var n int64
				if err := rows.Scan(&id, &n); err != nil {
					break
				}
				w := "unknown"
				if id != nil && *id != "" {
					w = *id
				}
				if _, seen := workers[w]; !seen {
					workerOrder = append(workerOrder, w)
				}
				workers[w] += n
			}
			rows.Close()
		}
	}
	var others []string
	for _, w := range workerOrder {
		if w != p.WorkerID {
			others = append(others, fmt.Sprintf("%s:%d", w, workers[w]))
		}
	}
	othersStr := "none"
	if len(others) > 0 {
		othersStr = strings.Join(others, ", ")
	}
	for i, n := range names {
		if n == "" {
			names[i] = "default"
		}
	}
	slices.Sort(names)
	schemasStr := strings.Join(names[:min(20, len(names))], ", ")
	if len(names) > 20 {
		schemasStr += fmt.Sprintf(" +%d more", len(names)-20)
	}
	slog.InfoContext(ctx, fmt.Sprintf("[WORKER_STATS] worker=%s slots=%d/%d | reserved: [%s] | shared=%d/%d(avail=%d) | "+
		"global: pending=%d (queried=%d/%d schemas: %s) | others: %s | pool: %s | proc: %s | my_active: %s",
		p.WorkerID, inFlight, p.MaxSlots, reservedStr, inShared, sharedSize, max(0, sharedSize-inShared),
		globalPending, len(names), len(schemas), schemasStr, othersStr, p.poolStats(), procStats(), processingStr))
	if globalPending > 0 {
		logPendingBreakdown(ctx, breakdown)
	}
	return nil
}

func logPendingBreakdown(ctx context.Context, breakdown map[string]*pendingBucket) {
	if len(breakdown) == 0 {
		return
	}
	types := make([]string, 0, len(breakdown))
	for k := range breakdown {
		types = append(types, k)
	}
	slices.Sort(types)
	parts := make([]string, len(types))
	for i, k := range types {
		b := breakdown[k]
		parts[i] = fmt.Sprintf("%s: total=%d payload_null=%d retry_blocked=%d assigned=%d", k, b.total, b.payloadNull, b.retryBlocked, b.assigned)
	}
	slog.InfoContext(ctx, "[PENDING_BREAKDOWN] "+strings.Join(parts, " | "))
}

func (p *Poller) poolStats() string {
	if p.Pool == nil {
		return "unavailable"
	}
	s := p.Pool.Stat()
	idle := s.IdleConns()
	return fmt.Sprintf("size=%d limits=%d-%d idle=%d in_use=%d", s.TotalConns(), p.Pool.MinSize(), s.MaxConns(), idle, s.TotalConns()-idle)
}

func procStats() string {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return "unavailable"
	}
	peak := float64(ru.Maxrss)
	if runtime.GOOS != "darwin" {
		peak *= 1024
	}
	peakMB := peak / (1024 * 1024)
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return fmt.Sprintf("peak_rss_mb=%.0f", peakMB)
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return fmt.Sprintf("peak_rss_mb=%.0f", peakMB)
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return fmt.Sprintf("peak_rss_mb=%.0f", peakMB)
	}
	return fmt.Sprintf("rss_mb=%.0f peak_rss_mb=%.0f", float64(pages*int64(os.Getpagesize()))/(1024*1024), peakMB)
}

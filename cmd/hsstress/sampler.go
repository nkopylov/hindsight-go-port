package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

// i3PerRun is I3 counted per claim: a fold marks its peers processing in the leader's claim
// transaction, with the leader's worker and claim time, so one run holds several rows.
const i3PerRun = `SELECT bank_id, operation_type, serialization_key, count(DISTINCT (worker_id, claimed_at)) AS runs
FROM public.async_operations
WHERE status = 'processing' AND serialization_key IS NOT NULL
GROUP BY 1, 2, 3
HAVING count(DISTINCT (worker_id, claimed_at)) > 1`

// sampled are the snapshot invariants of G4.8 p.1 checked every 100 ms: I1-I5 from
// harness/sql/invariants, with I3 per run (i3_raw, the row count, is kept for the record).
var sampled = []struct{ name, file string }{
	{"queue_i1_processing_owned", "queue_i1_processing_owned.sql"},
	{"queue_i2_pending_not_owned", "queue_i2_pending_not_owned.sql"},
	{"queue_i3_one_run_per_key", ""},
	{"queue_i3_raw_rows_per_key", "queue_i3_one_run_per_key.sql"},
	{"queue_i4_one_run_per_bank", "queue_i4_one_run_per_bank.sql"},
	{"queue_i5_payloadless_not_processing", "queue_i5_payloadless_not_processing.sql"},
}

// SampleHit is the record of one sampled invariant.
type SampleHit struct {
	Name    string   `json:"name"`
	Samples int      `json:"samples_with_rows"`
	MaxRows int      `json:"max_rows"`
	FirstAt float64  `json:"first_at,omitempty"`
	Rows    []string `json:"rows,omitempty"`
}

// SamplerReport is DIR/sampler.json.
type SamplerReport struct {
	Samples  int         `json:"samples"`
	Errors   int         `json:"errors"`
	LastErr  string      `json:"last_error,omitempty"`
	Invalids []SampleHit `json:"invariants"`
}

type sampler struct {
	conn  *pgx.Conn
	sqls  []string
	mu    sync.Mutex
	rep   SamplerReport
	start time.Time
}

func newSampler(ctx context.Context, url, root string) (*sampler, error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, "SET search_path = public"); err != nil {
		return nil, err
	}
	s := &sampler{conn: conn}
	for _, inv := range sampled {
		sql := i3PerRun
		if inv.file != "" {
			b, err := os.ReadFile(filepath.Join(root, "harness", "sql", "invariants", inv.file))
			if err != nil {
				return nil, err
			}
			sql = string(b)
		}
		s.sqls = append(s.sqls, sql)
		s.rep.Invalids = append(s.rep.Invalids, SampleHit{Name: inv.name})
	}
	return s, nil
}

func (s *sampler) countSQL() string {
	parts := make([]string, len(s.sqls))
	for i, q := range s.sqls {
		parts[i] = fmt.Sprintf("(SELECT count(*) FROM (\n%s\n) x%d)", strings.TrimRight(q, "\n; "), i)
	}
	return "SELECT " + strings.Join(parts, ",\n")
}

func (s *sampler) loop(ctx context.Context, start time.Time) {
	s.start = start
	q := s.countSQL()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	defer func() { _ = s.conn.Close(context.Background()) }()
	counts := make([]int, len(s.sqls))
	dest := make([]any, len(counts))
	for i := range counts {
		dest[i] = &counts[i]
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.conn.QueryRow(qctx, q).Scan(dest...)
		cancel()
		s.mu.Lock()
		s.rep.Samples++
		if err != nil {
			if ctx.Err() == nil {
				s.rep.Errors++
				s.rep.LastErr = err.Error()
			}
			s.mu.Unlock()
			continue
		}
		var hits []int
		for i, n := range counts {
			if n == 0 {
				continue
			}
			h := &s.rep.Invalids[i]
			if h.Samples == 0 {
				h.FirstAt = time.Since(start).Seconds()
			}
			h.Samples++
			h.MaxRows = max(h.MaxRows, n)
			if len(h.Rows) < 10 {
				hits = append(hits, i)
			}
		}
		s.mu.Unlock()
		for _, i := range hits {
			_, rows, err := invariants.Eval(ctx, s.conn, s.sqls[i], 3)
			if err != nil {
				continue
			}
			at := fmt.Sprintf("%.1fs ", time.Since(start).Seconds())
			s.mu.Lock()
			for _, r := range rows {
				s.rep.Invalids[i].Rows = append(s.rep.Invalids[i].Rows, at+r)
			}
			s.mu.Unlock()
		}
	}
}

func (s *sampler) report() SamplerReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rep
}

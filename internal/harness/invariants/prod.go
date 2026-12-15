package invariants

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	harnesssql "github.com/nkopylov/hindsight-go-port/harness/sql"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// ErrViolated is the error of a check whose gate invariants have rows.
var ErrViolated = errors.New("invariants violated")

// ProdSuite is the suite of the nightly production check, from the SQL embedded in the binary.
func ProdSuite() (*Suite, error) {
	s, err := loadSuite(harnesssql.FS)
	if err != nil {
		return nil, err
	}
	s.Invariants = slices.DeleteFunc(s.Invariants, func(inv Invariant) bool {
		// a retry in the future is normal on a running clock; production keeps VECTOR_INDEX_MIN_ROWS=0
		return inv.Name == "queue_no_future_retry" || slices.Contains(inv.Requires, RequireLazyVectorIndexes)
	})
	for i := range s.Invariants {
		switch inv := &s.Invariants[i]; inv.Name {
		case "links_semantic_self_once": // FC-1, H-59: curation breaks it
			inv.Severity = Info
		case "chunks_index_dense": // a running retain commits chunks out of order
			inv.Phase = PhaseAfterQuiescence
		}
	}
	prod, err := loadDir(harnesssql.FS, "invariants/prod")
	if err != nil {
		return nil, err
	}
	s.Invariants = append(s.Invariants, prod...)
	return s, nil
}

// ProdOptions of ProdCheck. Out is the JSON report file ("" writes none); Wait is how long to retry the connection.
type ProdOptions struct {
	URL  string
	Out  string
	Wait time.Duration
}

// ProdReport is the JSON report of ProdCheck. Samples hold ids of the database.
type ProdReport struct {
	CheckedAt string   `json:"checked_at"`
	OK        bool     `json:"ok"`
	Summary   string   `json:"summary"`
	Error     string   `json:"error,omitempty"`
	Quiescent bool     `json:"quiescent"`
	Results   []Result `json:"results"`
}

// ProdCheck runs ProdSuite on the database in a read-only session. The report is written also when the check could
// not run; the error is ErrViolated when a gate invariant has rows.
func ProdCheck(ctx context.Context, o ProdOptions, w io.Writer) error {
	rep := ProdReport{CheckedAt: clock.Format(clock.Real{}.Now())}
	run, err := prodRunAll(ctx, o)
	if err != nil {
		rep.Error, rep.Summary = err.Error(), "could not run"
	} else {
		rep.OK, rep.Results = run.OK, run.Results
		rep.summarize()
		if !rep.OK {
			err = ErrViolated
		}
		if werr := run.WriteText(w); werr != nil {
			return werr
		}
	}
	if _, werr := fmt.Fprintln(w, rep.Summary); werr != nil {
		return werr
	}
	if o.Out != "" {
		b, jerr := json.MarshalIndent(rep, "", "  ")
		if jerr != nil {
			return jerr
		}
		if werr := os.WriteFile(o.Out, append(b, '\n'), 0o600); werr != nil {
			return errors.Join(err, werr)
		}
	}
	return err
}

func prodRunAll(ctx context.Context, o ProdOptions) (Report, error) {
	suite, err := ProdSuite()
	if err != nil {
		return Report{}, err
	}
	conn, err := connectReadOnly(ctx, o.URL, o.Wait)
	if err != nil {
		return Report{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	return Run(ctx, conn, suite, Options{VectorIndexes: true, DetectQuiescence: true})
}

// summarize counts the results; it names invariants and holds no data.
func (r *ProdReport) summarize() {
	n := map[string]int{}
	failed := ""
	r.Quiescent = true
	for _, res := range r.Results {
		st := res.Status()
		n[st]++
		if st == "FAIL" {
			failed += fmt.Sprintf(" %s=%d", res.Name, res.Rows)
		}
		if res.Skipped == SkippedNotQuiescent {
			r.Quiescent = false
		}
	}
	queue := "quiescent"
	if !r.Quiescent {
		queue = "queue busy"
	}
	r.Summary = fmt.Sprintf("%d invariants: %d pass, %d fail, %d warn, %d info, %d skipped (%s)",
		len(r.Results), n["PASS"], n["FAIL"], n["WARN"], n["INFO"], n["SKIP"], queue)
	if failed != "" {
		r.Summary += "; rows:" + failed
	}
}

// connectReadOnly opens a session whose every transaction is read-only, retrying until wait has passed.
func connectReadOnly(ctx context.Context, url string, wait time.Duration) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["application_name"] = "hsinvariants"
	cfg.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.RuntimeParams["statement_timeout"] = "300000"
	for start := clock.MonoNow(); ; time.Sleep(time.Second) {
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err == nil || clock.Since(start) >= wait {
			return conn, err
		}
	}
}

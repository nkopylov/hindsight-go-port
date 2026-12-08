package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/recallcmp"
)

// kindGolden is a recall-compare side answered from a golden file.
const kindGolden = "golden"

// cancelledLogs are the lines both servers log when a recall stops because its client left:
// while running, or while queued for admission.
var cancelledLogs = []string{"[RECALL CANCELLED]", "admission abandoned: lane=recall"}

func execAll(ctx context.Context, db *pgx.Conn, stmts []string) error {
	for _, q := range stmts {
		if _, err := db.Exec(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}

// sendRow sends one row to one side: under the row's table lock when it has one, and, for a row
// that disconnects, reads the answer the client never saw from the side's log (499 when the
// recall was cancelled).
func sendRow(ctx context.Context, c *http.Client, dbURL, schema, logPath, baseURL string, r *recallcmp.Row) (recallcmp.Response, error) {
	if r.Lock != "" {
		lock, err := pgx.Connect(ctx, dbURL+"?application_name=hsrun-lock")
		if err != nil {
			return recallcmp.Response{}, err
		}
		defer func() { _ = lock.Close(context.Background()) }()
		tx, err := lock.Begin(ctx)
		if err != nil {
			return recallcmp.Response{}, err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, "LOCK TABLE "+pgx.Identifier{schema, r.Lock}.Sanitize()+" IN ACCESS EXCLUSIVE MODE"); err != nil {
			return recallcmp.Response{}, err
		}
	}
	if r.DisconnectMS <= 0 {
		return postRecall(ctx, c, baseURL+r.RequestPath(), r.Body)
	}
	before, err := countInFile(logPath, cancelledLogs)
	if err != nil {
		return recallcmp.Response{}, err
	}
	rctx, cancel := context.WithTimeout(ctx, time.Duration(r.DisconnectMS)*time.Millisecond)
	resp, err := postRecall(rctx, c, baseURL+r.RequestPath(), r.Body)
	cancel()
	if err == nil {
		return resp, nil
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		return recallcmp.Response{}, err
	}
	deadline := clock.MonoNow().Add(10 * time.Second)
	for {
		n, err := countInFile(logPath, cancelledLogs)
		if err != nil {
			return recallcmp.Response{}, err
		}
		if n > before {
			return recallcmp.Response{Status: 499}, nil
		}
		if clock.Since(deadline) > 0 {
			return recallcmp.Response{}, fmt.Errorf("client left after %dms but %s logged no %q", r.DisconnectMS, logPath, cancelledLogs)
		}
		select {
		case <-ctx.Done():
			return recallcmp.Response{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func countInFile(path string, subs []string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, s := range subs {
		n += strings.Count(string(b), s)
	}
	return n, nil
}

// RecallGolden is a file of recorded recall answers (testdata/recall/http): the run's
// environment and, per row, the request and side A's answer.
type RecallGolden struct {
	Profile  string            `json:"profile"`
	Snapshot string            `json:"snapshot"`
	T0       string            `json:"t0"`
	Set      map[string]string `json:"set,omitempty"`
	Cases    []RecallCase      `json:"cases"`
}

// RecallCase is one recorded request; Response is the body text and Temporal the analyzer
// windows the recording classified it with.
type RecallCase struct {
	recallcmp.Row
	AnalyzerPath string              `json:"analyzer_path"`
	Temporal     *recallcmp.Temporal `json:"temporal,omitempty"`
	Status       int                 `json:"status"`
	Response     string              `json:"response"`
}

func recordHTTP(path string, g RecallGolden, rows []*recallcmp.Row, results [][2]*recallcmp.Side,
	temps map[string]*recallcmp.Temporal) error {
	for i, r := range rows {
		a := results[i][0].Resp
		g.Cases = append(g.Cases, RecallCase{Row: *r, AnalyzerPath: r.AnalyzerPath, Temporal: temps[r.ID], Status: a.Status, Response: string(a.Body)})
	}
	return writeFile(path, g)
}

func loadGolden(path string) (*RecallGolden, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	g := &RecallGolden{}
	if err := json.Unmarshal(b, g); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if g.Profile == "" || g.Snapshot == "" || g.T0 == "" || len(g.Cases) == 0 {
		return nil, fmt.Errorf("%s: needs profile, snapshot, t0 and cases", path)
	}
	seen := map[string]bool{}
	for _, c := range g.Cases {
		if seen[c.ID] {
			return nil, fmt.Errorf("%s: case %s twice", path, c.ID)
		}
		seen[c.ID] = true
	}
	return g, nil
}

func (g *RecallGolden) rows() []*recallcmp.Row {
	out := make([]*recallcmp.Row, len(g.Cases))
	for i := range g.Cases {
		r := g.Cases[i].Row
		r.AnalyzerPath = g.Cases[i].AnalyzerPath
		out[i] = &r
	}
	return out
}

func (g *RecallGolden) temporals() map[string]*recallcmp.Temporal {
	out := map[string]*recallcmp.Temporal{}
	for _, c := range g.Cases {
		out[c.ID] = c.Temporal
	}
	return out
}

func (g *RecallGolden) response(id string) recallcmp.Response {
	for _, c := range g.Cases {
		if c.ID == id {
			var body []byte
			if c.Response != "" {
				body = []byte(c.Response)
			}
			return recallcmp.Response{Status: c.Status, Body: body}
		}
	}
	return recallcmp.Response{}
}

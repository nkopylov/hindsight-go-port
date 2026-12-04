package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// C22 (03 §6.2, §11 item 8; 14 §5): SHOW of every postgresql.exact.conf setting, and the session GUCs
// the reference sets on its pool connections (set_config on acquire) and inside retain's link probe
// (SET LOCAL), captured from log_statement=all under exact-mock with one retain.

// wantSession are the values the 1.3.0 code should send under exact-mock (05 §3, 14 §9):
// _vector_index.py high_recall / low_latency, memory_engine.py _init_connection, embedding_model_id.
var wantSession = []gucRow{
	{Scope: "session", Name: "hnsw.ef_search", Value: "200"},
	{Scope: "session", Name: "hnsw.iterative_scan", Value: "strict_order"},
	{Scope: "session", Name: "hnsw.max_scan_tuples", Value: "4000"},
	{Scope: "session", Name: "pg_trgm.similarity_threshold", Value: "0.3"},
	{Scope: "session", Name: "jit", Value: "off"},
	{Scope: "session", Name: "max_parallel_workers_per_gather", Value: "0"},
	{Scope: "session", Name: "hindsight.embedding_model", Value: "openai:openai/text-embedding-3-small:1536"},
	{Scope: "local", Name: "hnsw.ef_search", Value: "60"},
	{Scope: "local", Name: "hnsw.iterative_scan", Value: "off"},
	// alembic e8c1a4f7b2d9 and f2a6d8c4b1e9 (startup migrations only)
	{Scope: "local", Name: "lock_timeout", Value: "10s"},
}

type gucRow struct {
	Scope string `json:"scope"` // conf | session | local
	Name  string `json:"name"`
	Value string `json:"value"`          // conf: value in the file; session/local: value the reference sent
	Show  string `json:"show,omitempty"` // SHOW after applying the value on a fresh connection
	Count int    `json:"count,omitempty"`
	OK    bool   `json:"ok"`
}

type c22Details struct {
	Profile    string   `json:"profile"`
	Conf       []gucRow `json:"conf"`
	Session    []gucRow `json:"session"`
	Missing    []gucRow `json:"missing,omitempty"`    // expected but never sent
	Unexpected []gucRow `json:"unexpected,omitempty"` // sent but not expected
}

var (
	setConfigCall = regexp.MustCompile(`set_config\(\$(\d+), \$(\d+), false\)`)
	setLocal      = regexp.MustCompile(`(?i)^SET LOCAL ([a-z_.]+) = (.+)$`)
)

func c22(ctx context.Context, e *env) (*result, error) {
	pre, err := e.preload("2026-03-01 09:00:00")
	if err != nil {
		return nil, err
	}
	pg, err := e.startPG(ctx, pre, "log_statement = 'all'\n")
	if err != nil {
		return nil, err
	}
	defer func() { _ = pg.Stop() }()
	sk, err := startSink()
	if err != nil {
		return nil, err
	}
	defer func() { _ = sk.Close() }()

	logPath := filepath.Join(e.runDir, "postgres.log")
	from := fileSize(logPath)
	ref, err := e.startRef(ctx, "exact-mock", pg.DatabaseURL(), sk.URL, pre)
	if err != nil {
		return nil, err
	}
	bank := ref.BaseURL + "/v1/default/banks/c22"
	err = post(ctx, http.MethodPut, bank, `{}`)
	if err == nil {
		err = post(ctx, http.MethodPost, bank+"/memories",
			`{"items":[{"content":"Alice moved to Berlin and opened a small bakery near the river.","timestamp":"2026-02-28T10:00:00Z"},`+
				`{"content":"Bob visited Alice's bakery in Berlin and bought rye bread.","timestamp":"2026-02-28T11:00:00Z"}]}`)
	}
	if stopErr := ref.Stop(); err == nil {
		err = stopErr
	}
	if err != nil {
		return nil, err
	}

	recs, err := readLog(logPath, from)
	if err != nil {
		return nil, err
	}
	seen := map[[3]string]int{}
	for i, r := range recs {
		s, ok := statement(r)
		if !ok {
			continue
		}
		if m := setLocal.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
			seen[[3]string{"local", m[1], strings.Trim(m[2], "'")}]++
			continue
		}
		calls := setConfigCall.FindAllStringSubmatch(s, -1)
		if len(calls) == 0 || !strings.HasPrefix(strings.TrimSpace(s), "SELECT set_config(") {
			continue
		}
		var p map[string]string
		for j := i + 1; j < len(recs) && recs[j].PID == r.PID; j++ {
			if recs[j].Level == "DETAIL" {
				p = params(recs[j])
				break
			}
			if recs[j].Level == "LOG" {
				break
			}
		}
		for _, c := range calls {
			seen[[3]string{"session", p["$"+c[1]], p["$"+c[2]]}]++
		}
	}

	conn, err := pgx.Connect(ctx, pg.DatabaseURL())
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pg_trgm"); err != nil {
		return nil, err
	}

	d := c22Details{Profile: "exact-mock"}
	conf, err := confSettings(filepath.Join(e.root, "harness", "pg", "postgresql.exact.conf"))
	if err != nil {
		return nil, err
	}
	ok := true
	for _, c := range conf {
		var show string
		if err := conn.QueryRow(ctx, "SELECT current_setting($1)", c.Name).Scan(&show); err != nil {
			return nil, fmt.Errorf("SHOW %s: %w", c.Name, err)
		}
		c.Show, c.OK = show, show == c.Value
		ok = ok && c.OK
		d.Conf = append(d.Conf, c)
	}

	want := map[[3]string]bool{}
	for _, w := range wantSession {
		want[[3]string{w.Scope, w.Name, w.Value}] = true
		if seen[[3]string{w.Scope, w.Name, w.Value}] == 0 {
			d.Missing = append(d.Missing, w)
			ok = false
		}
	}
	keys := make([][3]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.SliceStable(keys, func(i, j int) bool { return strings.Join(keys[i][:], "\x00") < strings.Join(keys[j][:], "\x00") })
	for _, k := range keys {
		row := gucRow{Scope: k[0], Name: k[1], Value: k[2], Count: seen[k], OK: want[k]}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return nil, err
		}
		if err := tx.QueryRow(ctx, "SELECT set_config($1, $2, true)", k[1], k[2]).Scan(&row.Show); err != nil {
			row.Show = "error: " + err.Error()
			row.OK = false
		}
		_ = tx.Rollback(ctx)
		if !want[k] {
			d.Unexpected = append(d.Unexpected, row)
			ok = false
		}
		d.Session = append(d.Session, row)
	}
	sum := fmt.Sprintf("%d conf settings, %d session/local GUC values sent; %d missing, %d unexpected",
		len(d.Conf), len(d.Session), len(d.Missing), len(d.Unexpected))
	return &result{Expected: ok, Summary: sum, Details: d}, nil
}

// confSettings reads "name = value" lines; quotes are dropped, the rest is what SHOW should print.
func confSettings(path string) ([]gucRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []gucRow
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		name, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		out = append(out, gucRow{Scope: "conf", Name: strings.TrimSpace(name), Value: strings.Trim(strings.TrimSpace(val), "'")})
	}
	return out, sc.Err()
}

func post(ctx context.Context, method, url, body string) error {
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s", method, url, resp.Status)
	}
	return nil
}

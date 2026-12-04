package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// C23 (03 §7, 17 F1): the reference started on an empty database under exact.env; the DDL it runs
// (log_statement=ddl) and its pg_dump --schema-only against the committed 03 dump, both canonical.

const committedSchema = "docs/research/03-schema-public-1.3.0-dim1536.sql"

type c23Details struct {
	Profile         string `json:"profile"`
	DDLStatements   int    `json:"ddl_statements"`
	DDLSHA256       string `json:"ddl_sha256"`
	DDLFile         string `json:"ddl_file"`
	DumpLines       int    `json:"dump_lines"`
	DumpSHA256      string `json:"dump_sha256"`
	CommittedSHA256 string `json:"committed_sha256"`
	Equal           bool   `json:"equal"`
	DiffFile        string `json:"diff_file,omitempty"`
	DiffLines       int    `json:"diff_lines"`
	// a second start on the same database, then a third after dropping the mental-models HNSW index
	// (the C20 fallback): which DDL each runs
	RestartDDL       []string `json:"restart_ddl"`
	AfterDropDDL     []string `json:"after_drop_ddl"`
	MMIndexRecreated bool     `json:"mm_index_recreated"`
}

func c23(ctx context.Context, e *env) (*result, error) {
	pre, err := e.preload("2026-03-01 09:00:00")
	if err != nil {
		return nil, err
	}
	pg, err := e.startPG(ctx, pre, "log_statement = 'ddl'\n")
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
	// startStop runs the reference once and returns the DDL it issued (the log from before its start).
	startStop := func() ([]string, error) {
		from := fileSize(logPath)
		ref, err := e.startRef(ctx, "exact", pg.DatabaseURL(), sk.URL, pre)
		if err != nil {
			return nil, err
		}
		if err := ref.Stop(); err != nil {
			return nil, err
		}
		recs, err := readLog(logPath, from)
		if err != nil {
			return nil, err
		}
		var out []string
		for _, r := range recs {
			if s, ok := statement(r); ok {
				out = append(out, strings.TrimRight(s, " \n;")+";")
			}
		}
		return out, nil
	}
	first, err := startStop()
	if err != nil {
		return nil, err
	}
	var ddl bytes.Buffer
	for _, s := range first {
		ddl.WriteString(s + "\n")
	}
	n := len(first)
	d := c23Details{Profile: "exact", DDLStatements: n, DDLSHA256: sha(ddl.Bytes()), DDLFile: rel(e, "ddl.sql")}
	if err := os.WriteFile(filepath.Join(e.runDir, "ddl.sql"), ddl.Bytes(), 0o644); err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, filepath.Join(e.pgBin, "pg_dump"), "--schema-only", "--no-owner",
		"--no-privileges", "--exclude-schema=harness", pg.DatabaseURL())
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("pg_dump: %w\n%s", err, stderr.String())
	}
	got := canonicalSchema(raw)
	committed, err := os.ReadFile(filepath.Join(e.root, committedSchema))
	if err != nil {
		return nil, err
	}
	want := canonicalSchema(committed)
	if err := os.WriteFile(filepath.Join(e.runDir, "schema.sql"), got, 0o644); err != nil {
		return nil, err
	}
	d.DumpLines = bytes.Count(got, []byte("\n"))
	d.DumpSHA256, d.CommittedSHA256 = sha(got), sha(want)
	d.Equal = bytes.Equal(got, want)
	if !d.Equal {
		wantPath := filepath.Join(e.runDir, "committed.canonical.sql")
		if err := os.WriteFile(wantPath, want, 0o644); err != nil {
			return nil, err
		}
		diff, _ := exec.CommandContext(ctx, "/usr/bin/diff", "-u", wantPath, filepath.Join(e.runDir, "schema.sql")).Output()
		d.DiffFile = rel(e, "schema.diff")
		d.DiffLines = bytes.Count(diff, []byte("\n"))
		if err := os.WriteFile(filepath.Join(e.runDir, "schema.diff"), diff, 0o644); err != nil {
			return nil, err
		}
	}
	if d.RestartDDL, err = startStop(); err != nil {
		return nil, err
	}
	conn, err := pgx.Connect(ctx, pg.DatabaseURL())
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "DROP INDEX public.idx_mental_models_embedding_hnsw"); err != nil {
		return nil, err
	}
	if d.AfterDropDDL, err = startStop(); err != nil {
		return nil, err
	}
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = 'public'
		AND indexname = 'idx_mental_models_embedding_hnsw')`).Scan(&d.MMIndexRecreated); err != nil {
		return nil, err
	}
	sum := fmt.Sprintf("%d DDL statements at startup; canonical pg_dump (%d lines) ", n, d.DumpLines)
	if d.Equal {
		sum += "byte-equal to " + committedSchema
	} else {
		sum += fmt.Sprintf("differs from %s (%d diff lines)", committedSchema, d.DiffLines)
	}
	sum += fmt.Sprintf("; restart: %d DDL; restart after dropping the mental-models HNSW index: %d DDL, index recreated: %v",
		len(d.RestartDDL), len(d.AfterDropDDL), d.MMIndexRecreated)
	return &result{Expected: d.Equal && n > 0, Summary: sum, Details: d}, nil
}

var (
	dumpNoise   = regexp.MustCompile(`(?m)^(\\(un)?restrict .*|-- Dumped (from|by) .*)\n`)
	perBankHNSW = regexp.MustCompile(`idx_mu_emb_(worl|expr|obsv)_[0-9a-f]{16}`)
)

// canonicalSchema is the 03 §7 canonicalisation of a pg_dump --schema-only.
func canonicalSchema(b []byte) []byte {
	b = dumpNoise.ReplaceAll(b, nil)
	return perBankHNSW.ReplaceAll(b, []byte("idx_mu_emb_${1}_<BANKUID>"))
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func rel(e *env, name string) string {
	r, _ := filepath.Rel(e.root, filepath.Join(e.runDir, name))
	return r
}

// Package schemadump parses, canonicalises and cleans plain pg_dump --schema-only output (03 §7).
package schemadump

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Entry is one pg_dump TOC entry: its comment header and the text up to the next header.
type Entry struct {
	Header, Body       string
	Name, Type, Schema string
}

// Dump is a parsed pg_dump; Bytes reproduces the input exactly.
type Dump struct {
	Prelude string
	Entries []Entry
	Trailer string
}

var (
	headerRe  = regexp.MustCompile(`(?m)^--\n-- (?:Data for )?Name: (.*); Type: (.*); Schema: (.*); Owner: .*\n--\n`)
	noiseRe   = regexp.MustCompile(`(?m)^(\\(un)?restrict .*|-- Dumped (from|by) .*)\n`)
	perBankRe = regexp.MustCompile(`idx_mu_emb_(worl|expr|obsv)_([0-9a-f]{16})`)
	setLineRe = regexp.MustCompile(`(?m)^(SET [a-z_]+ = .*;|SELECT pg_catalog\.set_config\(.*\);)\n`)
)

const trailerMark = "--\n-- PostgreSQL database dump complete\n--\n"

// Parse splits a plain-format dump into prelude, entries and trailer.
func Parse(b []byte) (*Dump, error) {
	s := string(b)
	locs := headerRe.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return nil, fmt.Errorf("schemadump: no TOC entries")
	}
	d := &Dump{Prelude: s[:locs[0][0]]}
	for i, l := range locs {
		end := len(s)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		d.Entries = append(d.Entries, Entry{Header: s[l[0]:l[1]], Body: s[l[1]:end],
			Name: s[l[2]:l[3]], Type: s[l[4]:l[5]], Schema: s[l[6]:l[7]]})
	}
	last := &d.Entries[len(d.Entries)-1]
	if i := strings.Index(last.Body, trailerMark); i >= 0 {
		d.Trailer, last.Body = last.Body[i:], last.Body[:i]
	}
	if !bytes.Equal(d.Bytes(), b) {
		return nil, fmt.Errorf("schemadump: parse does not round-trip")
	}
	return d, nil
}

// Bytes is the dump text.
func (d *Dump) Bytes() []byte {
	var b strings.Builder
	b.WriteString(d.Prelude)
	for _, e := range d.Entries {
		b.WriteString(e.Header)
		b.WriteString(e.Body)
	}
	b.WriteString(d.Trailer)
	return []byte(b.String())
}

// BankNames maps schema → first 16 hex digits of banks.internal_id → bank_id.
type BankNames map[string]map[string]string

// Canonical strips the per-dump noise and replaces the uid in per-bank HNSW index names with
// <bank_id> (<BANKUID> when the bank is unknown, e.g. banks is nil); the INDEX entries are then
// re-sorted by (schema, name) as pg_dump sorts them, so the order no longer depends on random uids.
func Canonical(raw []byte, banks BankNames) ([]byte, error) {
	d, err := Parse(noiseRe.ReplaceAll(raw, nil))
	if err != nil {
		return nil, err
	}
	for i := range d.Entries {
		e := &d.Entries[i]
		label := func(m string) string {
			sub := perBankRe.FindStringSubmatch(m)
			id, ok := banks[e.Schema][sub[2]]
			if !ok {
				id = "BANKUID"
			}
			return "idx_mu_emb_" + sub[1] + "_<" + id + ">"
		}
		e.Header = perBankRe.ReplaceAllStringFunc(e.Header, label)
		e.Body = perBankRe.ReplaceAllStringFunc(e.Body, label)
		e.Name = perBankRe.ReplaceAllStringFunc(e.Name, label)
	}
	for i := 0; i < len(d.Entries); {
		j := i
		for j < len(d.Entries) && d.Entries[j].Type == "INDEX" {
			j++
		}
		if j == i {
			i++
			continue
		}
		run := d.Entries[i:j]
		sort.SliceStable(run, func(a, b int) bool {
			if run[a].Schema != run[b].Schema {
				return run[a].Schema < run[b].Schema
			}
			return run[a].Name < run[b].Name
		})
		i = j
	}
	return d.Bytes(), nil
}

// SchemaDDL is the DDL of the objects in one schema: the bodies of its entries without the
// pg_dump session SET lines, each trimmed and followed by one blank line.
func SchemaDDL(d *Dump, schema string) []Entry {
	var out []Entry
	for _, e := range d.Entries {
		if e.Schema != schema {
			continue
		}
		e.Body = strings.Trim(setLineRe.ReplaceAllString(e.Body, ""), "\n") + "\n\n"
		out = append(out, e)
	}
	return out
}

// Join concatenates entry bodies.
func Join(es []Entry) string {
	var b strings.Builder
	for _, e := range es {
		b.WriteString(e.Body)
	}
	return b.String()
}

// Run execs pg_dump --schema-only --no-owner --no-privileges with extra args on url.
func Run(ctx context.Context, pgBin, url string, args ...string) ([]byte, error) {
	argv := append([]string{"--schema-only", "--no-owner", "--no-privileges"}, args...)
	cmd := exec.CommandContext(ctx, filepath.Join(pgBin, "pg_dump"), append(argv, url)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TZ=UTC"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("pg_dump: %w\n%s", err, stderr.String())
	}
	return out, nil
}

// LoadBankNames reads banks.internal_id of every schema that has a banks table.
func LoadBankNames(ctx context.Context, conn *pgx.Conn) (BankNames, error) {
	rows, err := conn.Query(ctx, `SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = 'banks' AND c.relkind = 'r' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	schemas, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := BankNames{}
	for _, s := range schemas {
		rows, err := conn.Query(ctx, `SELECT left(replace(internal_id::text, '-', ''), 16), bank_id FROM `+
			pgx.Identifier{s, "banks"}.Sanitize())
		if err != nil {
			return nil, err
		}
		m := map[string]string{}
		var uid, id string
		if _, err := pgx.ForEachRow(rows, []any{&uid, &id}, func() error { m[uid] = id; return nil }); err != nil {
			return nil, err
		}
		out[s] = m
	}
	return out, nil
}

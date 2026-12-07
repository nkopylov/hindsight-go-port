// Package catalog prints the catalog fingerprint of one schema (03 §7): columns, constraints,
// indexes without the per-bank HNSW ones, and routine bodies.
package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Names inside the schema and in public print unqualified (search_path = schema, public; index
// definitions always qualify their table, so that prefix is cut), so two schemas with the same
// objects have the same fingerprint.
var queries = []struct{ kind, sql string }{
	{"column", `SELECT c.relname, a.attname, format_type(a.atttypid, a.atttypmod),
		CASE WHEN a.attnotnull THEN 'not null' ELSE 'null' END,
		'default=' || coalesce(pg_get_expr(d.adbin, d.adrelid), ''),
		'generated=' || a.attgenerated::text || ' identity=' || a.attidentity::text
	FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
	JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
	LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
	WHERE n.nspname = $1 AND c.relkind IN ('r', 'p')
	ORDER BY c.relname, a.attnum`},
	{"constraint", `SELECT c.relname, co.conname, pg_get_constraintdef(co.oid)
	FROM pg_constraint co JOIN pg_class c ON c.oid = co.conrelid JOIN pg_namespace n ON n.oid = co.connamespace
	WHERE n.nspname = $1 ORDER BY c.relname, co.conname`},
	{"index", `SELECT indexname, replace(replace(indexdef, ' ON ONLY ' || quote_ident($1) || '.', ' ON ONLY '),
		' ON ' || quote_ident($1) || '.', ' ON ') FROM pg_indexes
	WHERE schemaname = $1 AND indexname !~ '^idx_mu_emb_(worl|expr|obsv)_[0-9a-f]{16}$' ORDER BY indexname`},
	{"routine", `SELECT p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')', md5(p.prosrc)
	FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1
		AND NOT EXISTS (SELECT 1 FROM pg_depend dep WHERE dep.classid = 'pg_proc'::regclass AND dep.objid = p.oid AND dep.deptype = 'e')
	ORDER BY 1`},
}

// perBankIndexes are the per-bank HNSW indexes with the uid in each name replaced by <bank_id>
// (via banks.internal_id; <BANKUID> when no bank has it), sorted by that canonical name.
const perBankIndexes = `SELECT name, def FROM (SELECT regexp_replace(i.indexname, '_[0-9a-f]{16}$', '_<' || coalesce(b.bank_id, 'BANKUID') || '>') AS name,
		regexp_replace(replace(i.indexdef, ' ON ' || quote_ident($1) || '.', ' ON '),
			'^CREATE INDEX (idx_mu_emb_[a-z]{4})_[0-9a-f]{16} ', 'CREATE INDEX \1_<' || coalesce(b.bank_id, 'BANKUID') || '> ') AS def
	FROM pg_indexes i LEFT JOIN banks b ON left(replace(b.internal_id::text, '-', ''), 16) = substring(i.indexname from '[0-9a-f]{16}$')
	WHERE i.schemaname = $1 AND i.indexname ~ '^idx_mu_emb_(worl|expr|obsv)_[0-9a-f]{16}$') s ORDER BY name COLLATE "C"`

// Fingerprint returns one line per catalog fact and the sha256 of those lines.
func Fingerprint(ctx context.Context, conn *pgx.Conn, schema string) (text, sum string, err error) {
	return fingerprint(ctx, conn, schema, false)
}

// FingerprintWithBanks is Fingerprint plus one "bankindex" line per per-bank HNSW index, named
// after its bank; the schema must have a banks table.
func FingerprintWithBanks(ctx context.Context, conn *pgx.Conn, schema string) (text, sum string, err error) {
	return fingerprint(ctx, conn, schema, true)
}

func fingerprint(ctx context.Context, conn *pgx.Conn, schema string, banks bool) (text, sum string, err error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('search_path', quote_ident($1) || ', public', true)`, schema); err != nil {
		return "", "", err
	}
	var b strings.Builder
	qs := queries
	if banks {
		qs = append(qs[:len(qs):len(qs)], struct{ kind, sql string }{"bankindex", perBankIndexes})
	}
	for _, q := range qs {
		rows, err := tx.Query(ctx, q.sql, schema)
		if err != nil {
			return "", "", fmt.Errorf("%s: %w", q.kind, err)
		}
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				rows.Close()
				return "", "", err
			}
			b.WriteString(q.kind)
			for _, v := range vals {
				fmt.Fprintf(&b, "\t%v", v)
			}
			b.WriteString("\n")
		}
		if err := rows.Err(); err != nil {
			return "", "", fmt.Errorf("%s: %w", q.kind, err)
		}
	}
	h := sha256.Sum256([]byte(b.String()))
	return b.String(), hex.EncodeToString(h[:]), nil
}

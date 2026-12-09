package admin

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const ownedSequencesSQL = `
        SELECT tbl.relname AS table_name,
               attr.attname AS column_name,
               seq_ns.nspname AS sequence_schema,
               seq.relname AS sequence_name,
               pg_seq.seqstart AS sequence_start,
               pg_seq.seqincrement AS sequence_increment,
               pg_seq.seqmin AS sequence_min,
               pg_seq.seqmax AS sequence_max
        FROM pg_catalog.pg_class AS tbl
        JOIN pg_catalog.pg_namespace AS tbl_ns ON tbl_ns.oid = tbl.relnamespace
        JOIN pg_catalog.pg_attribute AS attr
          ON attr.attrelid = tbl.oid AND attr.attnum > 0 AND NOT attr.attisdropped
        JOIN pg_catalog.pg_depend AS dep
          ON dep.refobjid = tbl.oid
         AND dep.refobjsubid = attr.attnum
         AND dep.classid = 'pg_catalog.pg_class'::regclass
         AND dep.refclassid = 'pg_catalog.pg_class'::regclass
         AND dep.deptype = 'i'
        JOIN pg_catalog.pg_class AS seq ON seq.oid = dep.objid AND seq.relkind = 'S'
        JOIN pg_catalog.pg_namespace AS seq_ns ON seq_ns.oid = seq.relnamespace
        JOIN pg_catalog.pg_sequence AS pg_seq ON pg_seq.seqrelid = seq.oid
        WHERE tbl_ns.nspname = $1
          AND tbl.relname = ANY($2::text[])
          AND attr.attidentity <> ''
          AND NOT pg_seq.seqcycle
        ORDER BY tbl.relname, attr.attnum
        `

type ownedSequence struct {
	table, column, seqSchema, seqName string
	start, increment, minV, maxV      int64
}

// syncOwnedSequences moves every non-cyclic identity sequence of tables past the restored values
// (setval(edge, true)), or back to its start when no value lies within its bounds.
func syncOwnedSequences(ctx context.Context, conn *pgx.Conn, schema string, tables []string) error {
	rows, err := conn.Query(ctx, ownedSequencesSQL, schema, tables)
	if err != nil {
		return err
	}
	seqs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ownedSequence, error) {
		var s ownedSequence
		err := r.Scan(&s.table, &s.column, &s.seqSchema, &s.seqName, &s.start, &s.increment, &s.minV, &s.maxV)
		return s, err
	})
	if err != nil {
		return err
	}
	for _, s := range seqs {
		aggregate := "MIN"
		if s.increment > 0 {
			aggregate = "MAX"
		}
		qualifiedTable := quoteIdent(schema) + "." + quoteIdent(s.table)
		column := quoteIdent(s.column)
		var edge *int64
		if err := conn.QueryRow(ctx, fmt.Sprintf("SELECT %s(%s) FROM %s WHERE %s BETWEEN %d AND %d",
			aggregate, column, qualifiedTable, column, s.minV, s.maxV)).Scan(&edge); err != nil {
			return err
		}
		qualifiedSequence := quoteIdent(s.seqSchema) + "." + quoteIdent(s.seqName)
		restart := s.start
		if edge != nil {
			restart = *edge
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER SEQUENCE %s RESTART WITH %d", qualifiedSequence, restart)); err != nil {
			return err
		}
		if edge != nil {
			var v int64
			if err := conn.QueryRow(ctx, "SELECT nextval($1::regclass)", qualifiedSequence).Scan(&v); err != nil {
				return err
			}
		}
	}
	return nil
}

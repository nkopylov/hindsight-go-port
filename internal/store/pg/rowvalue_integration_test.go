//go:build integration

package pg

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
)

// TestRowReaderIsPgx reads each value both ways; known tells whether the reader has to know it itself.
func TestRowReaderIsPgx(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, q := range []struct {
		known bool
		from  string
	}{
		{true, `unnest(ARRAY['', 'a', 'é漢😀', repeat('x', 128), repeat('y', 129), NULL])`},
		{true, `unnest(ARRAY['abc', NULL]::varchar[])`},
		{true, `unnest(ARRAY['ab  ']::char(5)[])`},
		{true, `unnest(ARRAY['public']::name[])`},
		{true, `unnest(ARRAY[0, -1, 32767, -32768]::int2[])`},
		{true, `unnest(ARRAY[0, -1, 2147483647, -2147483648]::int4[])`},
		{true, `unnest(ARRAY[0, -1, 9223372036854775807, -9223372036854775808]::int8[])`},
		{true, `unnest(ARRAY['0', '-0', '1.1', '3.4028235e38', '1e-45', 'NaN', 'Infinity', '-Infinity']::float4[])`},
		{true, `unnest(ARRAY['0', '-0', '1.1', '1.7976931348623157e308', '5e-324', 'Infinity', '-Infinity']::float8[])`},
		{true, `random() - 0.5 FROM generate_series(1, 500)`},
		{true, `(random() * 1000)::float4 FROM generate_series(1, 500)`},
		{true, `unnest(ARRAY[true, false, NULL])`},
		{true, `gen_random_uuid() FROM generate_series(1, 20)`},
		{true, `unnest(ARRAY['2026-12-24 01:02:03.456789', '2026-12-24 01:02:03', '1999-12-31 23:59:59.9', '1970-01-01', '1969-12-31 23:59:59.000001', '0001-01-01', '9999-12-31']::timestamp[])`},
		{true, `unnest(ARRAY['2026-12-24 01:02:03.456789+00', '2026-06-24 01:02:03+02', '1969-12-31 23:59:59.000001+00', '0001-01-02+00', '9999-12-30+00']::timestamptz[])`},
		{false, `unnest(ARRAY['infinity', '-infinity', '10000-01-01', '0044-03-15 BC']::timestamptz[])`},
		{false, `unnest(ARRAY['infinity', '10000-01-01', '0044-03-15 BC']::timestamp[])`},
		{true, `unnest(ARRAY['{"a": 1}', 'null', '[]']::json[])`},
		{true, `unnest(ARRAY['{"a": 1}', 'null', '"x"']::jsonb[])`},
		{true, `v::text[] FROM (VALUES ('{}'), ('{a}'), ('{a,b-c,é}')) x(v)`},
		{false, `v::text[] FROM (VALUES ('{NULL}'), ('{"NULL"}'), ('{"null"}'), ('{"a,b"}'), ('{"q\"\\"}'), ('{""}'), ('{"{"}'), ('{{a,b},{c,d}}'), ('[2:3]={a,b}'), ('{annulled}'), ('{" a"}')) x(v)`},
		{true, `v::varchar[] FROM (VALUES ('{a,b}')) x(v)`},
		{true, `ARRAY[gen_random_uuid(), gen_random_uuid()]`},
		{false, `ARRAY[gen_random_uuid(), NULL]`},
		{false, `unnest(ARRAY[1.5, 'NaN']::numeric[])`},
	} {
		for _, zone := range []string{"UTC", "Europe/Berlin", "America/New_York"} {
			if _, err := conn.Exec(ctx, "SET TimeZone = '"+zone+"'"); err != nil {
				t.Fatal(err)
			}
			for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeExec, pgx.QueryExecModeCacheDescribe} {
				rows, err := conn.Query(ctx, "SELECT "+q.from, mode)
				if err != nil {
					t.Fatal(q.from, err)
				}
				var fast rowReader
				for rows.Next() {
					fds := rows.FieldDescriptions()
					raw := rows.RawValues()
					got, ok := fast.values(fds, raw)
					vals, err := rows.Values()
					if err != nil {
						t.Fatal(err)
					}
					want, err := pyValue(&fds[0], vals[0], raw[0])
					if err != nil {
						t.Fatal(err)
					}
					if ok && !same(got[0], want) {
						t.Errorf("%s, %v, %s: %#v, want %#v", q.from, mode, zone, got[0], want)
					}
					if !ok && q.known && zone == "UTC" {
						t.Errorf("%s, %v: %#v is not read", q.from, mode, want)
					}
				}
				if rows.Err() != nil {
					t.Fatal(rows.Err())
				}
			}
		}
	}
}

func same(a, b any) bool {
	if x, ok := a.(float64); ok && x != x {
		y, ok := b.(float64)
		return ok && y != y
	}
	return reflect.DeepEqual(a, b)
}

func BenchmarkRecallRows(b *testing.B) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbtest.URL(b))
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	const sql = `SELECT gen_random_uuid() AS id, repeat('some text ', 15) AS text, 'ctx' AS context, now() AS event_date, now() AS occurred_start,
		now() AS occurred_end, now() AS mentioned_at, 'world' AS fact_type, 'doc-' || i AS document_id, 'chunk-' || i AS chunk_id, ARRAY['a', 'b'] AS tags,
		'{}'::jsonb AS metadata, 3 AS proof_count, 0.5::float8 AS similarity, NULL::float8 AS bm25_score, 'semantic' AS source FROM generate_series(1, 500) i`
	b.ReportAllocs()
	for b.Loop() {
		rows, err := conn.Query(ctx, sql, pgx.QueryExecModeCacheDescribe)
		if err != nil {
			b.Fatal(err)
		}
		recs, err := CollectRecords(rows)
		if err != nil {
			b.Fatal(err)
		}
		for _, r := range recs {
			if _, err := retrievalFromRecord(r); err != nil {
				b.Fatal(err)
			}
		}
	}
}

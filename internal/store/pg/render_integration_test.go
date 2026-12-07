//go:build integration

package pg

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// valuesSQL selects every column type of the 1.3.0 schema, plus the types expressions produce
// (float4, timestamp, numeric), with NULLs and NULL array elements.
const valuesSQL = `SELECT
  1::int2 AS i2, -2::int4 AS i4, 9007199254740993::int8 AS i8, true AS b,
  0.9::float4 AS f4, 0.1::float8 AS f8, 1e-7::float4 AS f4small, 'NaN'::float8 AS fnan,
  'x'::text AS t, 'v'::varchar(12) AS vc, ARRAY['a', NULL, 'ü']::text[] AS ta, ARRAY['b']::varchar[] AS va,
  '{}'::text[] AS tempty,
  '{"b": 1, "a": [1.5, "x", null], "ä": {"z": true}}'::jsonb AS jb, '{"b":1,  "a":2}'::json AS js, '"s"'::jsonb AS jstr,
  '[0.1,0.2,0.3]'::vector AS vec, 'a fat cat'::tsvector AS tsv, $$a:1A fat:2B,4C cat:5D 'it''s'$$::tsvector AS tsv2, '\x0102ff'::bytea AS by,
  '00000000-0000-4000-8000-0000000000AB'::uuid AS u,
  ARRAY['00000000-0000-4000-8000-000000000001', NULL]::uuid[] AS ua,
  '2026-01-02 03:04:05.123456+00'::timestamptz AS tz1, '2026-07-02 03:04:05+05:30'::timestamptz AS tz2,
  '0001-01-01 00:00:00+00'::timestamptz AS tzmin,
  '2026-01-02 03:04:05.5'::timestamp AS ts, date_trunc('month', '2026-03-15 10:00:00+00'::timestamptz AT TIME ZONE 'UTC') AS bucket,
  12.50::numeric AS num, 600::numeric AS num2, (-0.001)::numeric AS num3, 'NaN'::numeric AS numnan,
  0.0000001::numeric AS num4, 0.00::numeric AS num5, 1e20::numeric AS num6, 'Infinity'::numeric AS numinf, 123456789.000012345::numeric AS num7,
  10000::numeric AS num8, 0.000100::numeric AS num9, (-12345678.5)::numeric(20,4) AS num10, 0::numeric(5,2) AS num11,
  0.00000001::numeric AS num12, 1234.5678::numeric AS num13,
  (SELECT SUM(x) FROM (VALUES (2::bigint), (3)) v(x)) AS sumbig, COUNT(*) AS cnt,
  NULL::text AS nt, NULL::timestamptz AS ntz, NULL::jsonb AS njb, NULL::uuid AS nu, NULL::text[] AS nta`

func describe(v any) map[string]any {
	switch x := v.(type) {
	case nil:
		return map[string]any{"t": "NoneType"}
	case bool:
		return map[string]any{"t": "bool", "v": x}
	case int64:
		return map[string]any{"t": "int", "v": strconv.FormatInt(x, 10)}
	case float64:
		return map[string]any{"t": "float", "v": pyfmt.FloatRepr(x)}
	case string:
		var parsed any
		if j, err := pyjson.LoadsString(x); err == nil {
			s, err := pyjson.Dumps(j, pyjson.Options{EnsureASCII: true})
			if err != nil {
				panic(err)
			}
			parsed = s
		}
		return map[string]any{"t": "str", "v": x, "parsed": parsed}
	case time.Time:
		return map[string]any{"t": "datetime", "iso": pyfmt.Isoformat(x), "pydantic": `"` + PydanticDatetime(x) + `"`}
	case uuid.UUID:
		return map[string]any{"t": "UUID", "v": x.String()}
	case Decimal:
		return map[string]any{"t": "Decimal", "v": string(x)}
	case []byte:
		return map[string]any{"t": "bytes", "v": hex.EncodeToString(x)}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = describe(e)
		}
		return map[string]any{"t": "list", "v": out}
	}
	return map[string]any{"t": fmt.Sprintf("go:%T", v), "v": fmt.Sprint(v)}
}

func refPython(t *testing.T) string {
	if p := os.Getenv("HS_REF_PY"); p != "" {
		return p
	}
	p := filepath.Join(dbtest.RepoRoot(), ".venv-ref", "bin", "python")
	if _, err := os.Stat(p); err != nil {
		t.Skip("needs the reference venv (.venv-ref)")
	}
	return p
}

func TestRecordsVsAsyncpg(t *testing.T) {
	url := dbtest.URL(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS vector"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "SET TimeZone = 'Europe/Berlin'"); err != nil {
		t.Fatal(err)
	}
	time.Local = time.FixedZone("test-local", 3*3600)

	out, err := exec.Command(refPython(t), "-I", filepath.Join("testdata", "asyncpg_values.py"), url, valuesSQL).Output()
	if err != nil {
		t.Fatalf("asyncpg: %v %s", err, out)
	}
	var want [][2]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &want); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeExec, pgx.QueryExecModeCacheStatement} {
		t.Run(mode.String(), func(t *testing.T) {
			rows, err := conn.Query(ctx, valuesSQL, mode)
			if err != nil {
				t.Fatal(err)
			}
			recs, err := CollectRecords(rows)
			if err != nil {
				t.Fatal(err)
			}
			if len(recs) != 1 {
				t.Fatalf("%d records", len(recs))
			}
			rec := recs[0]
			if !reflect.DeepEqual(rec.Names(), names(want)) {
				t.Fatalf("columns: go %v, python %v", rec.Names(), names(want))
			}
			for i, w := range want {
				if mode != pgx.QueryExecModeExec && strings.HasPrefix(w[0].(string), "tsv") {
					continue
				}
				var g any
				b, _ := json.Marshal(describe(rec.Values()[i]))
				_ = json.Unmarshal(b, &g)
				if !reflect.DeepEqual(g, w[1]) {
					wb, _ := json.Marshal(w[1])
					t.Errorf("column %s:\npython %s\n    go %s", w[0], wb, b)
				}
				if gb, _ := json.Marshal(describe(rec.Get(w[0].(string)))); string(gb) != string(b) {
					t.Errorf("Get(%s) differs from Values()[%d]", w[0], i)
				}
			}
		})
	}
}

func names(rows [][2]any) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r[0].(string)
	}
	return out
}

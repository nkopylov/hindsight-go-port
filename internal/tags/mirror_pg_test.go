package tags

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

const (
	propSQLCases   = 10000
	propSQLRows    = 64
	propSQLRefresh = 500
)

// TestPropSQLMatchesMirror runs random tag filters as SQL over memory_units-shaped rows (tags
// character varying[] NOT NULL) and through the Go mirror; the kept row sets must be equal.
// And/or groups always have children: an empty one renders "()", which is not SQL.
func TestPropSQLMatchesMirror(t *testing.T) {
	url := os.Getenv("HS_PG_URL")
	if url == "" {
		t.Skip("HS_PG_URL runs it against Postgres")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, `CREATE TEMP TABLE mirror_rows (id integer PRIMARY KEY, tags character varying[] NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	r := oracletest.Rand(t)
	var rows []mirrorRow
	mismatches := 0
	for c := range propSQLCases {
		if c%propSQLRefresh == 0 {
			rows = make([]mirrorRow, propSQLRows)
			batch := &pgx.Batch{}
			batch.Queue(`TRUNCATE mirror_rows`)
			for i := range rows {
				tags := mirrorTags(r, 4)
				if tags == nil {
					tags = []string{}
				}
				rows[i] = mirrorRow{i, tags}
				batch.Queue(`INSERT INTO mirror_rows (id, tags) VALUES ($1, $2)`, i, tags)
			}
			if err := conn.SendBatch(ctx, batch).Close(); err != nil {
				t.Fatal(err)
			}
		}
		tags, match := mirrorTags(r, 3), Matches[r.IntN(len(Matches))]
		if r.IntN(3) == 0 {
			tags, match = nil, Any
		}
		groups := parsedGroups(t, mirrorGroups(r, false))
		plain, err := WhereClause(tags, 1, "", match)
		if err != nil {
			t.Fatal(err)
		}
		grouped, err := GroupsWhereClause(groups, plain.Next, "")
		if err != nil {
			t.Fatal(err)
		}
		sql := "SELECT id FROM mirror_rows WHERE TRUE " + plain.SQL + " " + grouped.SQL + " ORDER BY id"
		params := append(plain.Params, grouped.Params...)
		res, err := conn.Query(ctx, sql, params...)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		got, err := pgx.CollectRows(res, pgx.RowTo[int])
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		filtered, err := FilterByTags(rows, mirrorRowTags, tags, match)
		if err != nil {
			t.Fatal(err)
		}
		want := kept(FilterByGroups(filtered, mirrorRowTags, groups))
		if !slices.Equal(got, want) {
			mismatches++
			if mismatches <= 10 {
				t.Errorf("case %d: %s %q\nsql    %v\nmirror %v", c, sql, params, got, want)
			}
		}
	}
	t.Logf("%d cases over %d-row tables, %d mismatches", propSQLCases, propSQLRows, mismatches)
}

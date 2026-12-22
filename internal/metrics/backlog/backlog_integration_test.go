//go:build integration

package backlog

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

func TestCount(t *testing.T) {
	ctx := context.Background()
	p, err := pool.Open(ctx, pool.Options{URL: dbtest.URL(t), MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	const schema = "backlog_test"
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	// "empty" has the memories but no queue table: its operations are left out, not the rest.
	for _, sql := range []string{
		`DROP SCHEMA IF EXISTS backlog_test CASCADE`, `DROP SCHEMA IF EXISTS backlog_empty CASCADE`,
		`CREATE SCHEMA backlog_test`, `CREATE SCHEMA backlog_empty`,
		`CREATE TABLE backlog_test.memory_units (bank_id text, fact_type text, consolidated_at timestamptz, consolidation_failed_at timestamptz)`,
		`CREATE TABLE backlog_empty.memory_units (LIKE backlog_test.memory_units)`,
		`CREATE TABLE backlog_test.async_operations (bank_id text, operation_type text, status text)`,
		`INSERT INTO backlog_test.memory_units VALUES ('a','world',NULL,NULL), ('a','experience',NULL,NULL), ('b','world',NULL,NULL),
			('a','observation',NULL,NULL), ('a','world',now(),NULL), ('b','world',NULL,now())`,
		`INSERT INTO backlog_test.async_operations VALUES ('a','retain','pending'), ('b','retain','pending'), ('a',NULL,'failed'),
			('a','retain','completed'), ('a','consolidation','processing')`,
	} {
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { _, _ = c.Exec(ctx, `DROP SCHEMA backlog_test CASCADE; DROP SCHEMA backlog_empty CASCADE`) }()

	store := pg.New(fq.Names{Configured: "public"})
	count := func(perBank bool) []string {
		b, err := Count(ctx, p, store, perBank)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, o := range b.Operations {
			if o.Schema == schema {
				out = append(out, fmt.Sprintf("op %s %s %q %d", o.Type, o.Status, o.BankID, o.N))
			}
		}
		for kind, l := range map[string][]metrics.MemoryCount{"waiting": b.Unconsolidated, "failed": b.FailedConsolidated} {
			for _, m := range l {
				if strings.HasPrefix(m.Schema, "backlog_") {
					out = append(out, fmt.Sprintf("%s %s %q %d", kind, m.Schema, m.BankID, m.N))
				}
			}
		}
		slices.Sort(out)
		return out
	}
	for perBank, want := range map[bool][]string{
		false: {`failed backlog_empty "" 0`, `failed backlog_test "" 1`, `op consolidation processing "" 1`, `op retain pending "" 2`,
			`op unknown failed "" 1`, `waiting backlog_empty "" 0`, `waiting backlog_test "" 3`},
		true: {`failed backlog_test "b" 1`, `op consolidation processing "a" 1`, `op retain pending "a" 1`, `op retain pending "b" 1`,
			`op unknown failed "a" 1`, `waiting backlog_test "a" 2`, `waiting backlog_test "b" 1`},
	} {
		if got := count(perBank); !slices.Equal(got, want) {
			t.Errorf("perBank %v:\n got %q\nwant %q", perBank, got, want)
		}
	}
}

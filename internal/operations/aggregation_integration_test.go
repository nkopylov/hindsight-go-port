//go:build integration

package operations_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var aggStates = []string{"completed", "failed", "cancelled", "processing"}

// aggErrors are the failed children's messages by position: positions 0 and 1 differ, so two
// failures there tie in the rollup's most-common count.
var aggErrors = []string{"RuntimeError: boom", "  ValueError: other\n", "RuntimeError: boom"}

type aggCase struct {
	n      int
	states []string
	parent string
	kids   []string
}

func aggCases() []aggCase {
	var out []aggCase
	for n := 2; n <= 3; n++ {
		total := 1
		for range n {
			total *= len(aggStates)
		}
		for k := range total {
			c := aggCase{n: n}
			x := k
			for range n {
				c.states = append(c.states, aggStates[x%len(aggStates)])
				x /= len(aggStates)
			}
			idx := len(out)
			c.parent = fmt.Sprintf("00000000-0000-4000-8000-%08x0000", idx)
			for i := range n {
				c.kids = append(c.kids, fmt.Sprintf("00000000-0000-4000-8000-%08x%04x", idx, i+1))
			}
			out = append(out, c)
		}
	}
	return out
}

// allowedErrors is the set a failed parent's error_message may take: every most-common stripped
// failed-child message (the reference breaks the tie by the unordered query's row order).
func (c aggCase) allowedErrors(final []string) []string {
	counts := map[string]int{}
	best := 0
	for i, s := range final {
		if s != "failed" {
			continue
		}
		m := pyfmt.Strip(aggErrors[i])
		counts[m]++
		best = max(best, counts[m])
	}
	var out []string
	for m, n := range counts {
		if n == best {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return out
}

func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (c aggCase) insertSQL() string {
	var b strings.Builder
	b.WriteString(`INSERT INTO public.async_operations
		(operation_id, bank_id, operation_type, status, result_metadata, task_payload, error_message, worker_id, claimed_at, completed_at) VALUES`)
	fmt.Fprintf(&b, "\n(%s, 'agg', 'batch_retain', 'pending', %s, NULL, NULL, NULL, NULL, NULL)", sqlText(c.parent),
		sqlText(fmt.Sprintf(`{"items_count": %d, "total_tokens": 30, "num_sub_batches": %d, "is_parent": true}`, c.n, c.n)))
	for i, s := range c.states {
		errText, worker, claimed, completed := "NULL", "'w'", "now()", "NULL"
		if s == "completed" {
			completed = "now()"
		}
		if s == "failed" {
			errText = sqlText(aggErrors[i])
		}
		if s == "cancelled" {
			worker, claimed = "NULL", "NULL"
		}
		md := fmt.Sprintf(`{"items_count": 1, "parent_operation_id": "%s", "sub_batch_index": %d, "total_sub_batches": %d}`, c.parent, i+1, c.n)
		if s == "completed" {
			md = fmt.Sprintf(`{"items_count": 1, "parent_operation_id": "%s", "sub_batch_index": %d, "total_sub_batches": %d, "unit_ids_count": %d, "extraction_errors_count": %d, "extraction_errors_sample": ["e%d"]}`,
				c.parent, i+1, c.n, i+2, i%2, i)
		}
		fmt.Fprintf(&b, ",\n(%s, 'agg', 'retain', '%s', %s, '{\"type\": \"batch_retain\", \"bank_id\": \"agg\"}', %s, %s, %s, %s)",
			sqlText(c.kids[i]), s, sqlText(md), errText, worker, claimed, completed)
	}
	return b.String() + ";\n"
}

// TestParentAggregation puts every ordered combination of 2-3 children in {completed, failed,
// cancelled, processing} under a pending batch parent on both sides, then drives the rollup the
// way phase 1 can: GET the parent (self-heal), cancel each processing child (the cancel rollup),
// GET again, retry the parent, GET again. Answers and parent rows must match Python; a failed
// parent's message is compared as the set of most-common child messages.
func TestParentAggregation(t *testing.T) {
	p := newPairEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	p.advance(t, 1)
	p.replay(t, ctx, "bank", te("agg", "PUT", B+"agg", `{}`))
	cases := aggCases()
	var sql strings.Builder
	for _, c := range cases {
		sql.WriteString(c.insertSQL())
	}
	p.exec(t, ctx, sql.String())
	p.check(t, ctx, "seeded")
	ties := map[string][]string{}
	for i, c := range cases {
		p.advance(t, 2+i)
		final := slices.Clone(c.states)
		entries := []*testEntry{te("get-1", "GET", B+"agg/operations/"+c.parent, ``)}
		for k, s := range c.states {
			if s == "processing" {
				entries = append(entries, te(fmt.Sprintf("cancel-%d", k), "DELETE", B+"agg/operations/"+c.kids[k], ``))
				final[k] = "cancelled"
			}
		}
		get2 := te("get-2", "GET", B+"agg/operations/"+c.parent, ``)
		// Only the cancel rollup writes an error_message; the GET self-heal sets the status alone.
		if allowed := c.allowedErrors(final); len(allowed) > 1 && slices.Contains(c.states, "processing") {
			ties[c.parent] = allowed
			get2.ignore = []string{"error_message"}
		}
		if slices.Contains(final, "failed") {
			get2.ignore = append(get2.ignore, "completed_at") // Hindsight leaves it empty (P2-FC-8)
		}
		entries = append(entries, get2)
		p.replay(t, ctx, fmt.Sprintf("case%02d-%s", i, strings.Join(c.states, "-")), entries...)
	}
	// Ties: both sides must have picked one of the most-common messages; then both get the same one.
	type parentRow struct {
		status string
		err    *string
	}
	read := func(url string) map[string]parentRow {
		rows, err := p.connect(t, ctx, url).Query(ctx, `SELECT operation_id::text, status, error_message FROM public.async_operations
			WHERE bank_id = 'agg' AND operation_type = 'batch_retain'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]parentRow{}
		for rows.Next() {
			var id string
			var r parentRow
			if err := rows.Scan(&id, &r.status, &r.err); err != nil {
				t.Fatal(err)
			}
			out[id] = r
		}
		return out
	}
	ra, rb := read(p.dbA), read(p.dbB)
	for id, allowed := range ties {
		a, b := ra[id], rb[id]
		if a.status != b.status || a.err == nil || b.err == nil || !slices.Contains(allowed, *a.err) || !slices.Contains(allowed, *b.err) {
			t.Fatalf("tie parent %s: A %s %v, B %s %v, allowed %q", id, a.status, a.err, b.status, b.err, allowed)
		}
		p.exec(t, ctx, "UPDATE public.async_operations SET error_message = $2 WHERE operation_id = $1", id, allowed[0])
	}
	p.exec(t, ctx, "UPDATE public.async_operations SET completed_at = updated_at WHERE operation_type = 'batch_retain' AND status = 'failed' AND completed_at IS NULL")
	t.Logf("%d combinations, %d with a tie between child messages", len(cases), len(ties))
	p.check(t, ctx, "after-rollups")

	p.advance(t, 2+len(cases))
	var retries []*testEntry
	for i, c := range cases {
		retries = append(retries,
			te(fmt.Sprintf("case%02d-retry", i), "POST", B+"agg/operations/"+c.parent+"/retry", ``),
			te(fmt.Sprintf("case%02d-get", i), "GET", B+"agg/operations/"+c.parent, ``))
	}
	p.replay(t, ctx, "retry", retries...)
	p.check(t, ctx, "after-retry")
	p.replay(t, ctx, "cleanup", te("agg", "DELETE", B+"agg", ``))
	p.check(t, ctx, "cleanup")
}

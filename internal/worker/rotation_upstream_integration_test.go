//go:build integration

package worker

import (
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
)

// TestClaimBatchRotation is TestClaimBatchRotation and TestDynamicTenantDiscovery of test_worker.py, on real schemas.
func TestClaimBatchRotation(t *testing.T) {
	e := newUpEnv(t, dbtest.URL(t), "rotation_up")
	names := []string{"rot_a", "rot_b", "rot_c", "rot_d", "rot_e"}
	drop := func() {
		for _, s := range names {
			e.exec(`DROP SCHEMA IF EXISTS ` + s + ` CASCADE`)
		}
	}
	drop()
	t.Cleanup(drop)
	for _, s := range names {
		e.exec(`CREATE SCHEMA ` + s)
		for _, table := range []string{"banks", "async_operations"} {
			e.exec(`CREATE TABLE ` + s + `.` + table + ` (LIKE ` + e.tableOf(table) + ` INCLUDING ALL)`)
		}
	}
	run := func(name string, slots int, pending []int, fn func(t *testing.T, p *Poller, poll func() []string)) {
		e.sub(name, func(t *testing.T) {
			for i, s := range names {
				e.exec(`TRUNCATE ` + s + `.async_operations, ` + s + `.banks`)
				e.exec(`INSERT INTO ` + s + `.banks (bank_id, name) VALUES ('same', 'same')`)
				if i < len(pending) {
					e.exec(`INSERT INTO `+s+`.async_operations (operation_id, bank_id, operation_type, status, task_payload)
						SELECT gen_random_uuid(), 'same', 'test', 'pending', '{"type": "test"}' FROM generate_series(1, $1)`, pending[i])
				}
			}
			p := e.poller("test-rotation", nil)
			p.MaxSlots, p.Reservations = slots, nil
			p.Schemas = func() []string { return names[:len(pending)] }
			fn(t, p, func() []string {
				var served []string
				for _, task := range e.claim(p) {
					served = append(served, task.Schema)
				}
				return served
			})
		})
	}
	run("rotation_advances_past_serviced_schema", 1, []int{0, 5, 0}, func(t *testing.T, p *Poller, poll func() []string) {
		if got := poll(); !slices.Equal(got, []string{"rot_b"}) || p.nextSchema != 2 {
			t.Fatalf("served %v, next %d", got, p.nextSchema)
		}
	})
	run("rotation_advances_by_one_when_no_work", 1, []int{0, 0, 0}, func(t *testing.T, p *Poller, poll func() []string) {
		for _, want := range []int{1, 2, 0} {
			if got := poll(); len(got) != 0 || p.nextSchema != want {
				t.Fatalf("served %v, next %d, want %d", got, p.nextSchema, want)
			}
		}
	})
	run("small_tenant_not_starved_by_busy_tenant", 1, []int{1000, 1}, func(t *testing.T, _ *Poller, poll func() []string) {
		if got := append(poll(), poll()...); !slices.Equal(got, []string{"rot_a", "rot_b"}) {
			t.Fatalf("served %v", got)
		}
	})
	run("max_slots_greater_than_one_spreads_across_tenants", 3, []int{10, 10, 10, 10, 10}, func(t *testing.T, _ *Poller, poll func() []string) {
		if got := append(poll(), poll()...); !slices.Equal(got, []string{"rot_a", "rot_b", "rot_c", "rot_d", "rot_e", "rot_a"}) {
			t.Fatalf("served %v", got)
		}
	})
	run("backfills_when_only_one_tenant_has_work", 3, []int{0, 10, 0}, func(t *testing.T, _ *Poller, poll func() []string) {
		if got := poll(); !slices.Equal(got, []string{"rot_b", "rot_b", "rot_b"}) {
			t.Fatalf("served %v", got)
		}
	})
	run("poller_picks_up_new_tenants_without_restart", 10, []int{1, 1}, func(t *testing.T, p *Poller, poll func() []string) {
		known := names[:1]
		p.Schemas = func() []string { return known }
		first := poll()
		known = names[:2]
		if second := poll(); !slices.Equal(first, names[:1]) || !slices.Equal(second, names[1:2]) {
			t.Fatalf("served %v, then %v", first, second)
		}
	})
	run("shutdown_releases_every_claimed_schema", 2, []int{1, 1, 0}, func(t *testing.T, p *Poller, poll func() []string) {
		poll()
		if n := p.releaseOwnTasks(); n != 2 {
			t.Fatalf("released %d, want one task of each schema", n)
		}
	})
	run("terminal_status_goes_to_the_tasks_schema", 2, []int{1, 1}, func(t *testing.T, p *Poller, _ func() []string) {
		for _, task := range e.claim(p) {
			if err := (queueRows{p, task.Schema}).completed(e.ctx, task.OperationID); err != nil {
				t.Fatal(err)
			}
		}
		for _, s := range names[:2] {
			var n int
			if e.scan(`SELECT count(*) FROM `+s+`.async_operations WHERE status = 'completed'`, nil, &n); n != 1 {
				t.Fatalf("%s has %d completed operations", s, n)
			}
		}
	})
}

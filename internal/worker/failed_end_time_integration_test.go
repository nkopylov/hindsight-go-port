//go:build integration

package worker

import (
	"errors"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
)

// TestFailedOperationHasEndTime: every way to fail an operation or its batch parent sets
// completed_at. Hindsight leaves it empty in four of them (upstream #7855).
func TestFailedOperationHasEndTime(t *testing.T) {
	const schemaName = "worker_failed_end_time_it"
	e := newTerminalEnv(t, dbtest.URL(t), schemaName)
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + schemaName})
	if err != nil {
		t.Fatal(err)
	}
	eng := engine.New(cfg, e.db, apikey.None{Schema: schemaName}, clock.Real{})
	check := func(t *testing.T, ids ...string) {
		t.Helper()
		c, err := e.db.Acquire(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		for _, id := range ids {
			var status string
			var ended bool
			if err := c.QueryRow(e.ctx, `SELECT status, completed_at IS NOT NULL FROM `+e.table+` WHERE operation_id = $1`, id).Scan(&status, &ended); err != nil {
				t.Fatal(err)
			}
			if status != "failed" || !ended {
				t.Errorf("operation %s: status %s, has an end time: %v", id, status, ended)
			}
		}
	}
	batch := func(childStatus string) (parent, child string) {
		parent = e.insertRow("pending", "batch_retain", nil, `{}`)
		return parent, e.insert(childStatus, parent)
	}

	t.Run("task that is not retried", func(t *testing.T) {
		parent, child := batch("processing")
		operations.MarkFailed(e.ctx, eng, child, "ValueError: unreadable PDF", "")
		check(t, child, parent)
	})
	t.Run("worker", func(t *testing.T) {
		parent, child := batch("processing")
		e.exec(`UPDATE `+e.table+` SET retry_count = 100 WHERE operation_id = $1`, child)
		e.run(errors.New("boom"), child)
		check(t, child, parent)
	})
	t.Run("startup recovery", func(t *testing.T) {
		parent, _ := batch("failed")
		e.poller(nil).recover(e.ctx, time.Now().UTC().Add(time.Hour))
		check(t, parent)
	})
}

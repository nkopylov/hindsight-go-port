//go:build integration

package consolidation_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// runQueuedRefreshes runs the bank's pending refresh_mental_model tasks in place, as the
// synchronous task backend does.
func (s *stack) runQueuedRefreshes(bankID string) int {
	s.t.Helper()
	ctx := context.Background()
	e := engine.New(s.e.Config, s.e.Pool, apikey.None{Schema: stackSchema}, clock.Real{})
	h, err := handlers.New(handlers.Deps{Engine: e, Config: s.e.Config, Metrics: metrics.New(), Started: clock.MonoNow(), Embeddings: s.emb})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(h.Drain)
	svc, err := h.MentalModelRefresh()
	if err != nil {
		s.t.Fatal(err)
	}
	type op struct{ id, payload string }
	var ops []op
	s.withConn(func(c *tx.Conn) {
		rows, err := c.Query(ctx, `SELECT operation_id::text, task_payload::text FROM `+s.table("async_operations")+
			` WHERE bank_id = $1 AND operation_type = 'refresh_mental_model' AND status = 'pending' ORDER BY created_at`, bankID)
		if err != nil {
			s.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var o op
			if err := rows.Scan(&o.id, &o.payload); err != nil {
				s.t.Fatal(err)
			}
			ops = append(ops, o)
		}
	})
	for _, o := range ops {
		p, err := pyjson.LoadsString(o.payload)
		if err != nil {
			s.t.Fatal(err)
		}
		if _, err := svc.HandleTask(ctx, p.(*pyjson.OrderedMap), o.id); err != nil {
			s.t.Fatal(err)
		}
	}
	return len(ops)
}

func TestMentalModelWithTriggerIsRefreshedAfterConsolidationUpstream(t *testing.T) {
	s := newStack(t)
	b := s.bank("test-mm-refresh-trigger")
	trigger := pyjson.NewOrderedMap()
	trigger.Set("refresh_after_consolidation", true)
	row := s.createMentalModel(b, "User Preferences", "What are the user's preferences?", "Initial content about user preferences.", trigger)
	stored, err := pyjson.LoadsString(*row.Trigger)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := stored.(*pyjson.OrderedMap).Get("refresh_after_consolidation")
	fatalIf(t, v != true, "trigger %s", *row.Trigger)
	read := func() (time.Time, string) {
		var at time.Time
		var content string
		s.withConn(func(c *tx.Conn) {
			if err := c.QueryRow(context.Background(), `SELECT last_refreshed_at, content FROM `+s.table("mental_models")+
				` WHERE id = $1 AND bank_id = $2`, row.ID, b).Scan(&at, &content); err != nil {
				t.Fatal(err)
			}
		})
		return at, content
	}
	at0, c0 := read()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	s.retainSync(b, "The user prefers dark mode and uses keyboard shortcuts extensively.")
	slog.SetDefault(prev)
	fatalIf(t, !strings.Contains(logs.String(), "[5] Triggering refresh for 1 mental models with refresh_after_consolidation=true"),
		"the job summary should name the triggered refresh:\n%s", logs.String())
	fatalIf(t, s.runQueuedRefreshes(b) != 1, "one refresh should have been queued by the consolidation")
	at1, c1 := read()
	fatalIf(t, !at1.After(at0), "Mental model should have been refreshed after consolidation. Initial: %v, After: %v", at0, at1)
	fatalIf(t, c1 == c0, "Mental model content should have changed after refresh")
}

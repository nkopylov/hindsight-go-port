package worker

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const mmHistoryKindFailure = "refresh_failed"

// OnWallTimeout fires the failure notifications of a task the worker failed without the engine
// seeing the error: a refresh pauses (unless the ceiling hit a backoff or a permit queue), is
// recorded as failed and fires its failed webhook; a consolidation fires its failed webhook.
func (x *Executor) OnWallTimeout(ctx context.Context, t *Task, msg, stage string) {
	if t.Schema != "" {
		ctx = fq.WithSchema(ctx, t.Schema)
	}
	f := &effects{x: x, t: t, opID: payloadString(t, "operation_id")}
	switch payloadString(t, "type") {
	case "refresh_mental_model":
		bankID, mmID := payloadString(t, "bank_id"), payloadString(t, "mental_model_id")
		if !strings.HasSuffix(stage, ".backoff") && !strings.HasSuffix(stage, ".queued") {
			x.pauseAutomaticRefresh(ctx, bankID, mmID)
		}
		x.recordRefreshFailure(ctx, bankID, mmID, msg)
		if f.opID != "" {
			f.RefreshFailed(ctx, nil, msg)
		}
	case "consolidation":
		if f.opID != "" {
			f.ConsolidationFailed(ctx, msg)
		}
	}
}

// pauseAutomaticRefresh stamps the model's last_refresh_failed_at, which stops the automatic
// triggers. Best-effort: a failed write is logged.
func (x *Executor) pauseAutomaticRefresh(ctx context.Context, bankID, mmID string) {
	err := func() error {
		c, err := x.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		_, err = c.Exec(ctx, refreshFailedStampSQL(x.Engine.Names.Table(ctx, "mental_models")), bankID, mmID)
		return err
	}()
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to pause automatic refresh for mental model %s: %v", mmID, err))
	}
}

// recordRefreshFailure adds a failure row to the model's history trimmed to the configured cap.
// Best-effort: a failed write is logged.
func (x *Executor) recordRefreshFailure(ctx context.Context, bankID, mmID, msg string) {
	s := &x.Engine.Config.Static
	if !s.EnableMentalModelHistory {
		return
	}
	content := pyjson.NewOrderedMap()
	content.Set("kind", mmHistoryKindFailure)
	content.Set("outcome", "refresh_failed_error")
	content.Set("failure_reason", "unexpected_error")
	content.Set("error_message", msg)
	err := func() error {
		text, err := pyjson.Dumps(content, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		c, err := x.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		history := x.Engine.Names.Table(ctx, "mental_model_history")
		if _, err := c.Exec(ctx, mmHistoryInsertSQL(history), mmID, bankID, text); err != nil {
			return err
		}
		if s.MentalModelHistoryMaxEntries > 0 {
			_, err = c.Exec(ctx, mmHistoryTrimFailuresSQL(history), mmID, bankID, s.MentalModelHistoryMaxEntries)
		}
		return err
	}()
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to record refresh failure for mental model %s: %v", mmID, err))
	}
}

func refreshFailedStampSQL(table string) string {
	return "UPDATE " + table + " SET last_refresh_failed_at = now() " +
		"WHERE bank_id = $1 AND id = $2"
}

func mmHistoryInsertSQL(table string) string {
	return `
            INSERT INTO ` + table + ` (mental_model_id, bank_id, content, changed_at)
            VALUES ($1, $2, $3::jsonb, now())
            `
}

func mmHistoryTrimFailuresSQL(table string) string {
	kind := "content->>'kind' = '" + mmHistoryKindFailure + "'"
	return `
                DELETE FROM ` + table + `
                WHERE mental_model_id = $1 AND bank_id = $2
                  AND ` + kind + `
                  AND id NOT IN (
                      SELECT id FROM ` + table + `
                      WHERE mental_model_id = $1 AND bank_id = $2
                        AND ` + kind + `
                      ORDER BY changed_at DESC, id DESC
                      LIMIT $3
                  )
                `
}

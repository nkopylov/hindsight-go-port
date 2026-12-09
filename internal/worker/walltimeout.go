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
// seeing the error: a refresh is recorded as failed (without the pause when the ceiling hit a
// backoff or a permit queue) and fires its failed webhook; a consolidation fires its failed webhook.
func (x *Executor) OnWallTimeout(ctx context.Context, t *Task, msg, stage string) {
	if t.Schema != "" {
		ctx = fq.WithSchema(ctx, t.Schema)
	}
	f := &effects{x: x, t: t, opID: payloadString(t, "operation_id")}
	switch payloadString(t, "type") {
	case "refresh_mental_model":
		pause := !strings.HasSuffix(stage, ".backoff") && !strings.HasSuffix(stage, ".queued")
		x.recordRefreshFailure(ctx, payloadString(t, "bank_id"), payloadString(t, "mental_model_id"), msg, pause)
		if f.opID != "" {
			f.RefreshFailed(ctx, nil, msg)
		}
	case "consolidation":
		if f.opID != "" {
			f.ConsolidationFailed(ctx, msg)
		}
	}
}

// recordRefreshFailure stamps the model's last_refresh_failed_at when pause, and adds a failure
// row to its history trimmed to the configured cap. Best-effort: a failed write is logged.
func (x *Executor) recordRefreshFailure(ctx context.Context, bankID, mmID, msg string, pause bool) {
	s := &x.Engine.Config.Static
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
		names := x.Engine.Names
		if pause {
			if _, err := c.Exec(ctx, refreshFailedStampSQL(names.Table(ctx, "mental_models")), bankID, mmID); err != nil {
				return err
			}
		}
		if !s.EnableMentalModelHistory {
			return nil
		}
		history := names.Table(ctx, "mental_model_history")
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

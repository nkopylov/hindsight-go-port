package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm/permitwait"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// wallCeiling is how one task type's wall-clock ceiling is configured and enforced: absolute, or
// idle (every stage change restarts the clock), optionally not charging LLM permit queueing.
type wallCeiling struct {
	envVar             string
	seconds            func(s *config.StaticConfig) int
	extendsOnProgress  bool
	excludesPermitWait bool
}

var retainCeiling = wallCeiling{envVar: "HINDSIGHT_API_RETAIN_WALL_TIMEOUT",
	seconds: func(s *config.StaticConfig) int { return s.RetainWallTimeout }}

var wallCeilings = map[string]wallCeiling{
	"retain":              retainCeiling,
	"batch_retain":        retainCeiling,
	"file_convert_retain": retainCeiling,
	"consolidation": {envVar: "HINDSIGHT_API_CONSOLIDATION_WALL_TIMEOUT", extendsOnProgress: true,
		seconds: func(s *config.StaticConfig) int { return s.ConsolidationWallTimeout }},
	"refresh_mental_model": {envVar: "HINDSIGHT_API_REFLECT_WALL_TIMEOUT", excludesPermitWait: true,
		seconds: func(s *config.StaticConfig) int { return s.ReflectWallTimeout }},
}

// wallTimeoutFor is the ceiling of one task of taskType in seconds; ok is false when it is
// unbounded: an unmapped type, or a setting of 0 or less.
func wallTimeoutFor(s *config.StaticConfig, taskType string) (seconds int, c wallCeiling, ok bool) {
	c, mapped := wallCeilings[taskType]
	if !mapped || s == nil {
		return 0, c, false
	}
	seconds = c.seconds(s)
	return seconds, c, seconds > 0
}

func (c wallCeiling) describe(seconds int, taskType, stage string) string {
	what := fmt.Sprintf("Task exceeded the %ds wall-clock limit for '%s'", seconds, taskType)
	if c.extendsOnProgress {
		what = fmt.Sprintf("Task made no progress for %ds, its wall-clock limit for '%s' (each committed batch "+
			"restarts the clock, so this is a stall, not a slow job)", seconds, taskType)
	}
	return fmt.Sprintf("%s (stage=%s) and was cancelled. Raise %s if this is a legitimately long operation, "+
		"or set it to 0 to disable the limit.", what, stage, c.envVar)
}

// execute runs t under its type's wall-clock ceiling, with h bound as the task's stage. An
// execution the ceiling cut off that ends in an error is a *WallTimeoutError naming the stage it
// was in; a cancelled ctx wins over the ceiling.
func (p *Poller) execute(ctx context.Context, t *Task, taskType string, h *stage.Holder) error {
	ctx = stage.Bind(ctx, h)
	seconds, c, ok := wallTimeoutFor(p.Config, taskType)
	if !ok {
		return p.Execute(ctx, t)
	}
	timers := p.timers
	if timers == nil {
		timers = clock.Monotonic{}
	}
	limit := time.Duration(seconds) * time.Second
	ectx, cancel := context.WithCancel(ctx)
	defer cancel()
	d := clock.NewDeadline(timers, limit, cancel)
	if c.extendsOnProgress {
		h.SetOnProgress(func() { d.Reschedule(timers.Now().Add(limit)) })
	}
	if c.excludesPermitWait {
		ectx = permitwait.Excluding(ectx, d, limit, timers.Now)
	}
	err := p.Execute(ectx, t)
	h.SetOnProgress(nil)
	if d.Exit() && err != nil && ctx.Err() == nil {
		s := h.Stage()
		return &WallTimeoutError{Message: c.describe(seconds, taskType, s), Stage: s}
	}
	return err
}

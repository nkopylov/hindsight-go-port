package service

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	opIngest = "knowledge_ingest"
	opSearch = "knowledge_search"
)

// emitTiming records the phases of one ingest batch or search, a failed one too, and logs them.
func emitTiming(ctx context.Context, op, bankID string, documents int, t *kb.Timing) {
	phases, wall := t.Phases(), t.Wall().Seconds()
	if len(phases) == 0 {
		return
	}
	r := metrics.Default()
	for _, p := range phases {
		d := time.Duration(p.Seconds * float64(time.Second))
		if op == opIngest {
			r.RecordKnowledgeIngestPhase(ctx, p.Name, d, p.Calls)
		} else {
			r.RecordKnowledgeSearchPhase(ctx, p.Name, d)
		}
	}
	slices.SortStableFunc(phases, func(a, b kb.Phase) int { return cmp.Compare(b.Seconds, a.Seconds) })
	parts := make([]string, len(phases))
	for i, p := range phases {
		parts[i] = fmt.Sprintf("%s=%ss/%dc/%.0f%%", p.Name, millis(p.Seconds), p.Calls, math.RoundToEven(100*p.Seconds/wall))
	}
	slog.InfoContext(ctx, fmt.Sprintf("[%s-timing] bank=%s store=PostgresKnowledgeStore docs=%d wall=%ss 0.0KB/s | %s",
		op, cmp.Or(bankID, "-"), documents, millis(wall), strings.Join(parts, " ")))
}

func millis(seconds float64) string {
	rounded, err := pyfmt.RoundDigits(seconds, 3)
	if err != nil {
		rounded = seconds
	}
	return pyfmt.FloatRepr(rounded)
}

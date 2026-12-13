package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/memorydefense"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
)

// BlockedViolation is an item the bank's memory_defense policy refused.
type BlockedViolation struct {
	Index             int
	Detector, Message string
}

// MemoryDefenseAllBlockedError is a retain whose every item was refused; the API answers 422 with
// the violations.
type MemoryDefenseAllBlockedError struct{ Violations []BlockedViolation }

func (e *MemoryDefenseAllBlockedError) Error() string {
	return fmt.Sprintf("all %d items blocked by Memory Defense policy", len(e.Violations))
}

func (e *MemoryDefenseAllBlockedError) PyClass() string { return "MemoryDefenseAllBlockedError" }

// screen applies the bank's memory_defense policy to one document's items: a redacted text replaces
// the item's content, a blocked item is dropped, and each decision queues a webhook and an audit
// row. kept are the call positions of the items that stay, nil when none was dropped.
func (p *Pipeline) screen(ctx context.Context, req Request, items []Item, contents []Content) (_ []Item, _ []Content, kept []int, err error) {
	policy, err := memorydefense.ParsePolicy(req.Settings.MemoryDefense)
	if err != nil || !policy.Enabled {
		return items, contents, nil, err
	}
	items, contents = slices.Clone(items), slices.Clone(contents)
	var blocked []BlockedViolation
	for i := range contents {
		d := policy.Screen(contents[i].Content)
		if d == nil {
			kept = append(kept, i)
			continue
		}
		doc := docID(items[i])
		if doc == "" {
			doc = req.DocumentID
		}
		if d.Action == "block" {
			blocked = append(blocked, BlockedViolation{Index: i, Detector: d.Detector, Message: d.Message})
		} else {
			kept = append(kept, i)
			contents[i].Content = d.Redacted
			items[i] = withContent(items[i], d.Redacted)
		}
		p.fireDefense(ctx, req, doc, d)
		p.auditDefense(ctx, req.BankID, doc, d)
	}
	if len(blocked) == 0 {
		return items, contents, nil, nil
	}
	if len(kept) == 0 {
		return nil, nil, nil, &MemoryDefenseAllBlockedError{Violations: blocked}
	}
	for n, i := range kept {
		items[n], contents[n] = items[i], contents[i]
	}
	return items[:len(kept)], contents[:len(kept)], kept, nil
}

func anyList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

// fireDefense queues the memory_defense.triggered deliveries of a decision; a failure is logged.
func (p *Pipeline) fireDefense(ctx context.Context, req Request, documentID string, d *memorydefense.Decision) {
	if p.Webhooks == nil {
		return
	}
	data := pyjson.NewOrderedMap()
	data.Set("action", d.Action)
	data.Set("detector", d.Detector)
	if documentID != "" {
		data.Set("document_id", documentID)
	}
	data.Set("matched_types", anyList(d.MatchedTypes))
	data.Set("message", d.Message)
	if len(d.Hits) > 0 {
		hits := make([]any, len(d.Hits))
		for i, h := range d.Hits {
			m := pyjson.NewOrderedMap()
			m.Set("detector", h.Detector)
			m.Set("preview", h.Preview)
			hits[i] = m
		}
		data.Set("hits", hits)
	}
	err := func() error {
		c, err := p.Engine.Pool.AcquireWithRetry(ctx, time.Duration(p.Engine.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
		if err != nil {
			return err
		}
		defer c.Release()
		return p.Webhooks.FireEventWithConn(ctx, c.Conn, outbox.NewEvent(outbox.EventMemoryDefenseTriggered, req.BankID,
			req.OperationID, d.Action, p.Clock.Now().UTC(), data))
	}()
	if err != nil {
		slog.WarnContext(ctx, "memory_defense webhook delivery failed", "error", err)
	}
}

func (p *Pipeline) auditDefense(ctx context.Context, bankID, documentID string, d *memorydefense.Decision) {
	if p.Audit == nil || !p.Audit.ShouldLog(ctx, "memory_defense", &bankID) {
		return
	}
	m := pyjson.NewOrderedMap()
	m.Set("action", d.Action)
	m.Set("detector", d.Detector)
	if documentID != "" {
		m.Set("document_id", documentID)
	} else {
		m.Set("document_id", nil)
	}
	m.Set("matched_types", anyList(d.MatchedTypes))
	m.Set("message", d.Message)
	now := p.Audit.Now()
	p.Audit.Log(ctx, &audit.Record{Action: "memory_defense", Transport: "system", BankID: &bankID, StartedAt: now, EndedAt: &now, Metadata: m})
}

// alignResult gives the dropped items their empty slots back: one id list per submitted item.
func alignResult(r Result, kept []int, submitted int) Result {
	if kept == nil {
		return r
	}
	ids := make([][]string, submitted)
	for i := range ids {
		ids[i] = []string{}
	}
	for n, i := range kept {
		if n < len(r.MemoryIDs) {
			ids[i] = r.MemoryIDs[n]
		}
	}
	r.MemoryIDs = ids
	return r
}

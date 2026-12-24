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
	"github.com/nkopylov/hindsight-go-port/plugin"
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
		doc := docID(items[i])
		if doc == "" {
			doc = req.DocumentID
		}
		d, err := p.decide(ctx, policy, req.BankID, doc, contents[i])
		if err != nil {
			return nil, nil, nil, err
		}
		if d == nil {
			kept = append(kept, i)
			continue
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

// decide asks the plugin when there is one, else the built-in detector; nil lets the item pass.
func (p *Pipeline) decide(ctx context.Context, policy memorydefense.Policy, bankID, doc string, c Content) (*memorydefense.Decision, error) {
	if p.Engine == nil || p.Engine.Defense == nil {
		return policy.Screen(c.Content), nil
	}
	it := plugin.DefenseItem{Bank: bankID, Document: doc, Content: c.Content, Tags: c.Tags}
	for _, r := range policy.Rules {
		it.Rules = append(it.Rules, plugin.DefenseRule{On: r.On, Action: r.Action, Exclude: r.Exclude})
	}
	a, err := p.Engine.Defense.Screen(ctx, it)
	if err != nil {
		return nil, err
	}
	d := &memorydefense.Decision{Action: a.Action, Detector: a.Detector, Message: a.Message, MatchedTypes: a.MatchedTypes, Redacted: a.Content}
	for _, h := range a.Hits {
		d.Hits = append(d.Hits, memorydefense.Hit{Detector: h.Detector, Preview: h.Preview})
	}
	switch a.Action {
	case "", plugin.Allow:
		return nil, nil
	case plugin.Redact, plugin.Block:
		return d, nil
	}
	return nil, fmt.Errorf("the memory defense plugin answered the unknown action %q", a.Action)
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

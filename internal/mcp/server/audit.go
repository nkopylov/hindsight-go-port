package server

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Auditor is the audit log the transport writes tool calls to; *audit.Logger is one.
type Auditor interface {
	Now() time.Time
	ActionAllowed(action string) bool
	ShouldLog(ctx context.Context, action string, bankID *string) bool
	DestructiveOp(ctx context.Context, action, transport string, bankID *string) func(ok bool)
	Log(ctx context.Context, r *audit.Record)
}

const auditResultLimit = 4096

// audited runs a tools/call under its log line and, for an audited tool, its audit row. The
// action is the name as called; the bank is a truthy bank_id argument, else the session bank. A call
// with a bank_id that is not a string is refused and leaves no row.
func (h *Handler) audited(ctx context.Context, st *state, c *Call, run func(context.Context) (*Result, error)) (*Result, error) {
	request, _ := pyjson.Loads(c.Arguments)
	var bankID *string
	badBank := false
	if m, ok := request.(*pyjson.OrderedMap); ok {
		if v, ok := m.Get("bank_id"); ok {
			if s, ok := v.(string); ok && s != "" {
				bankID = &s
			} else {
				badBank = pyval.Truthy(v)
			}
		}
	}
	if bankID == nil && st.bank != "" {
		b := st.bank
		bankID = &b
	}

	start := clock.MonoNow()
	ok := false
	defer func() {
		status := "error"
		if ok {
			status = "ok"
		}
		slog.InfoContext(ctx, fmt.Sprintf("mcp tool=%s bank=%s status=%s duration_ms=%d", c.CalledAs, pyStrOpt(bankID), status, clock.Since(start).Milliseconds()))
	}()
	if h.o.Audit == nil {
		res, err := run(ctx)
		ok = err == nil
		return res, err
	}
	done := h.o.Audit.DestructiveOp(ctx, c.CalledAs, "mcp", bankID)
	defer func() { done(ok) }()

	if badBank || catalog.Unaudited[c.CalledAs] || !h.o.Audit.ActionAllowed(c.CalledAs) || !h.o.Audit.ShouldLog(ctx, c.CalledAs, bankID) {
		res, err := run(ctx)
		ok = err == nil
		return res, err
	}
	entry := &audit.Record{Action: c.CalledAs, Transport: "mcp", BankID: bankID, StartedAt: h.o.Audit.Now(), Request: request}
	if _, isMap := request.(*pyjson.OrderedMap); !isMap {
		entry.Request = pyjson.NewOrderedMap()
	}
	defer func() {
		ended := h.o.Audit.Now()
		entry.EndedAt = &ended
		h.o.Audit.Log(ctx, entry)
	}()
	res, err := run(ctx)
	if err != nil {
		return nil, err
	}
	ok = true
	m := pyjson.NewOrderedMap()
	m.Set("result", truncate(res.Text, auditResultLimit))
	if body, err := pyjson.Dumps(m, pyjson.Options{}); err == nil {
		entry.ResponseJSON = []byte(body)
	}
	return res, nil
}

func truncate(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

func pyStrOpt(s *string) string {
	if s == nil {
		return "None"
	}
	return *s
}

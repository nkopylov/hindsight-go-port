package tools

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/args"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/sessions"
)

func init() {
	register("list_sessions", func(ctx context.Context, x *call, a *catalog.ListSessionsArgs) (*server.Result, error) {
		return x.run(ctx, spec{bankID: a.BankID, action: "listing sessions"}, func(bank string) (any, error) {
			return x.sessions().List(ctx, x.rc(), bank, a.StartDate, a.EndDate, a.Cursor, a.Limit)
		})
	})
	register("search_sessions", func(ctx context.Context, x *call, a *catalog.SearchSessionsArgs) (*server.Result, error) {
		return x.run(ctx, spec{bankID: a.BankID, action: "searching sessions"}, func(bank string) (any, error) {
			return x.sessions().Search(ctx, x.rc(), bank, a.Query, a.SessionIDs, a.StartDate, a.EndDate, a.Role, a.Limit)
		})
	})
	register("get_session", func(ctx context.Context, x *call, a *catalog.GetSessionArgs) (*server.Result, error) {
		return x.run(ctx, spec{bankID: a.BankID, action: "reading a session"}, func(bank string) (any, error) {
			return x.sessions().Get(ctx, x.rc(), bank, a.SessionID, a.FromSeq, a.ToSeq, a.Limit)
		})
	})
}

func (x *call) sessions() *SessionTools {
	if x.Sessions == nil {
		return &SessionTools{}
	}
	return x.Sessions
}

// The session tools' limits (mcp_tools.py).
const (
	SessionsListMax    = 50
	SessionsSearchMax  = 25
	SessionsReadMax    = 60
	sessionsReadBudget = 32768
	sessionsReadMin    = 256
)

// SessionReader is what list_sessions, search_sessions and get_session read: a *sessions.Service.
type SessionReader interface {
	List(ctx context.Context, rc *engine.RequestContext, bankID string, q sessions.ListQuery) (*apiresp.SessionListResponse, error)
	Search(ctx context.Context, rc *engine.RequestContext, bankID string, q sessions.TurnSearch) ([]sessions.SearchHit, bool, error)
	ReadTurns(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string, fromSeq int64, toSeq *int64, limit int64) ([]*sessions.Turn, bool, error)
}

// SessionTools runs the bodies of the three session tools.
type SessionTools struct {
	Reader  SessionReader
	Enabled bool
}

func (s *SessionTools) require() error {
	if !s.Enabled || s.Reader == nil {
		return &toolError{"Sessions are not enabled on this server"}
	}
	return nil
}

// aware is _aware: an ISO 8601 argument, UTC when it names no zone; a bad one names the argument.
func aware(name string, v *string) (*time.Time, error) {
	if v == nil || *v == "" {
		return nil, nil
	}
	d, err := args.ParseTimestamp(*v)
	if err != nil {
		return nil, &toolError{name + ": " + err.Error()}
	}
	if !d.Aware {
		d.Aware, d.OffsetUS = true, 0
	}
	t := d.Time()
	return &t, nil
}

func modelDump(v apiresp.Appender) (any, error) {
	b, err := v.AppendJSON(nil)
	if err != nil {
		return nil, err
	}
	return pyjson.Loads(b)
}

func isDigits(s string) bool {
	for _, r := range s {
		if !pyre.IsDigit(r) {
			return false
		}
	}
	return s != ""
}

// List is _list_sessions.
func (s *SessionTools) List(ctx context.Context, rc *engine.RequestContext, bank string, startDate, endDate, cursor *string, limit int) (any, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	limit = max(1, min(limit, SessionsListMax))
	offset := 0
	if cursor != nil && *cursor != "" {
		if !isDigits(*cursor) {
			r, _ := pyfmt.Repr(*cursor)
			return nil, &toolError{fmt.Sprintf("cursor: %s is not a cursor; pass the next_cursor of the previous page", r)}
		}
		n, err := strconv.Atoi(*cursor)
		if err != nil {
			r, _ := pyfmt.Repr(*cursor)
			return nil, fmt.Errorf("invalid literal for int() with base 10: %s", r)
		}
		offset = n
	}
	start, err := aware("start_date", startDate)
	if err != nil {
		return nil, err
	}
	end, err := aware("end_date", endDate)
	if err != nil {
		return nil, err
	}
	page, err := s.Reader.List(ctx, rc, bank, sessions.ListQuery{Limit: int64(limit), Offset: int64(offset), Start: start, End: end})
	if err != nil {
		return nil, err
	}
	items := make([]any, len(page.Items))
	for i, it := range page.Items {
		if items[i], err = modelDump(it); err != nil {
			return nil, err
		}
	}
	var next any
	if following := offset + len(page.Items); following < page.Total {
		next = strconv.Itoa(following)
	}
	return om("sessions", items, "next_cursor", next), nil
}

// Search is _search_sessions.
func (s *SessionTools) Search(ctx context.Context, rc *engine.RequestContext, bank, query string, sessionIDs []string, startDate, endDate, role *string, limit int) (any, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	start, err := aware("start_date", startDate)
	if err != nil {
		return nil, err
	}
	end, err := aware("end_date", endDate)
	if err != nil {
		return nil, err
	}
	hits, more, err := s.Reader.Search(ctx, rc, bank, sessions.TurnSearch{Query: query, Limit: int64(max(1, min(limit, SessionsSearchMax))),
		SessionIDs: sessionIDs, Start: start, End: end, Role: role})
	if err != nil {
		return nil, err
	}
	out := apiresp.SessionSearchResponse{Hits: []apiresp.SessionSearchHit{}, More: more}
	for i := range hits {
		out.Hits = append(out.Hits, hits[i].Response())
	}
	return modelDump(out)
}

// clipTurn is _clip_turn: the turn's content, then each tool call's arguments, cut to allowed
// characters in all.
func clipTurn(t *sessions.Turn, allowed int) (out sessions.Turn, kept int, truncated bool) {
	cut := func(v string) string {
		v = pyfmt.Slice(v, 0, max(allowed-kept, 0))
		kept += pyfmt.Len(v)
		return v
	}
	out = *t
	out.Content = cut(t.Content)
	truncated = out.Content != t.Content
	if t.Role == "assistant" {
		out.ToolCalls = make([]sessions.ToolCall, len(t.ToolCalls))
		for i, c := range t.ToolCalls {
			text, ok := c.Arguments.(string)
			if !ok {
				text, _ = pyjson.Dumps(c.Arguments, pyjson.Options{})
			}
			if short := cut(text); short != text {
				truncated = true
				c.Arguments = short
			}
			out.ToolCalls[i] = c
		}
	}
	return out, kept, truncated
}

// Get is _get_session.
func (s *SessionTools) Get(ctx context.Context, rc *engine.RequestContext, bank, sessionID string, fromSeq int, toSeq *int, limit int) (any, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	var to *int64
	if toSeq != nil {
		n := int64(*toSeq)
		to = &n
	}
	turns, more, err := s.Reader.ReadTurns(ctx, rc, bank, sessionID, int64(max(1, fromSeq)), to, int64(max(1, min(limit, SessionsReadMax))))
	if errors.Is(err, sessions.ErrSessionNotFound) {
		return nil, notFound("Session '%s' not found", sessionID)
	}
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(turns))
	left, any_ := sessionsReadBudget, false
	for _, t := range turns {
		clipped, kept, truncated := clipTurn(t, max(left, sessionsReadMin))
		left -= kept
		d, err := modelDump(clipped.Response())
		if err != nil {
			return nil, err
		}
		if m, ok := d.(*pyjson.OrderedMap); ok && truncated {
			m.Set("truncated", true)
			any_ = true
		}
		out = append(out, d)
	}
	return om("turns", out, "more", more, "truncated", any_), nil
}

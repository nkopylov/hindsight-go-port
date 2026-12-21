package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/documents"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/memories"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/sessions"
)

func init() { registrars = append(registrars, (*Server).registerSessions) }

const sessionsRequireEnabled = "hindsight_api.api.http._require_sessions"

var sessionSettingFields = []string{"document", "thoughts", "drop_saved_turns", "index_tool_output", "tags", "context",
	"strategy", "observation_scopes"}

// Sessions is the session service; nil without a database.
func (s *Server) Sessions() *sessions.Service {
	if s.banks == nil {
		return nil
	}
	svc := sessions.New(s.d.Engine, s.banks, s.RetainEntry())
	if rs, err := s.reflectService(); err == nil {
		svc.Reflect = rs.Reflect
	}
	svc.Units = memories.New(s.d.Engine, s.banks).Get
	docs := documents.New(s.d.Engine, s.banks)
	svc.Chunks = func(ctx context.Context, rc *engine.RequestContext, chunkID string) (string, bool, error) {
		ch, err := docs.GetChunk(ctx, rc, chunkID)
		if err != nil || ch == nil {
			return "", false, err
		}
		return ch.ChunkText, true, nil
	}
	return svc
}

func (s *Server) registerSessions() error {
	if s.banks == nil {
		return nil
	}
	cfg := s.d.Engine.Config
	dep := func(call string, _ map[string]any) error {
		if call == sessionsRequireEnabled && !cfg.Static.EnableSessions {
			return errmap.New(http.StatusNotFound, "Sessions are not enabled on this server")
		}
		return nil
	}
	const base = "/v1/default/banks/{bank_id}/sessions"
	for _, r := range []struct {
		method, path string
		h            func(*Server, http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodPost, base + "/{session_id}", (*Server).appendSession},
		{http.MethodGet, base, (*Server).listSessions},
		{http.MethodGet, base + "/search", (*Server).searchSessions},
		{http.MethodGet, base + "/activity", (*Server).sessionActivity},
		{http.MethodGet, base + "/{session_id}", (*Server).getSession},
		{http.MethodGet, base + "/{session_id}/turns", (*Server).sessionTurns},
		{http.MethodPatch, base + "/{session_id}", (*Server).updateSession},
		{http.MethodDelete, base + "/{session_id}", (*Server).deleteSession},
	} {
		h := r.h
		if err := s.handleWith(r.method, r.path, dep, func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { h(s, w, r, b) }); err != nil {
			return err
		}
	}
	return nil
}

func sessionWhere(b *binding.Bound, tail string) string {
	bankID, _ := b.Values["bank_id"].(string)
	where := "/v1/default/banks/" + bankID + "/sessions"
	if id, ok := b.Values["session_id"].(string); ok {
		where += "/" + id
	}
	return where + tail
}

func writeSessionError(w http.ResponseWriter, err error, where string) {
	if errors.Is(err, sessions.ErrSessionNotFound) {
		errmap.Write(w, errmap.New(http.StatusNotFound, "Session not found"))
		return
	}
	WriteError(w, err, where)
}

func modelOf(v any) *binding.Model {
	m, _ := v.(*binding.Model)
	return m
}

func sessField(m *binding.Model, k string) any {
	v, _ := mmField(m, k)
	return v
}

func plainValue(v any) any {
	switch x := v.(type) {
	case *binding.Model:
		return x.Dump()
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = plainValue(e)
		}
		return out
	}
	return v
}

// settingFields are the settings fields m sets to a non-null value.
func settingFields(m *binding.Model) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for _, k := range sessionSettingFields {
		if v := sessField(m, k); v != nil {
			out.Set(k, plainValue(v))
		}
	}
	return out
}

func contentText(v any) string {
	switch x := v.(type) {
	case string:
		return sessions.TextOf(x)
	case []any:
		var parts []string
		for _, p := range x {
			pm := modelOf(p)
			if fieldString(pm, "type") == "text" {
				if t := fieldString(pm, "text"); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return sessions.TextOf(strings.Join(parts, "\n"))
	}
	return ""
}

func sessionMessage(m *binding.Model) sessions.Message {
	msg := sessions.Message{ID: fieldString(m, "id"), Role: fieldString(m, "role"), Content: contentText(sessField(m, "content"))}
	if d, ok := sessField(m, "timestamp").(binding.DateTime); ok {
		t := d.T.UTC()
		msg.Timestamp = &t
	}
	if l, ok := sessField(m, "tool_calls").([]any); ok {
		for _, c := range l {
			cm := modelOf(c)
			fn := modelOf(sessField(cm, "function"))
			tc := sessions.ToolCall{ID: fieldString(cm, "id"), Type: fieldString(cm, "type"), Name: fieldString(fn, "name"),
				Arguments: plainValue(sessField(fn, "arguments"))}
			if tc.Type == "" {
				tc.Type = "function"
			}
			msg.ToolCalls = append(msg.ToolCalls, tc)
		}
	}
	if mc := modelOf(sessField(m, "model_call")); mc != nil {
		msg.ModelCall = mc.Dump()
	}
	if id, ok := sessField(m, "tool_call_id").(string); ok {
		msg.ToolCallID = &id
	}
	msg.IsError, _ = sessField(m, "is_error").(bool)
	return msg
}

func int64Value(v any) (int64, bool) {
	if n := intArg(v, 0); v != nil && n.IsInt64() {
		return n.Int64(), true
	}
	return 0, false
}

func (s *Server) appendSession(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	sessionID, _ := b.Values["session_id"].(string)
	if sessionID == "search" {
		errmap.Write(w, errmap.New(http.StatusBadRequest, "'search' is reserved; pick another session id"))
		return
	}
	body, ok := b.Model("request")
	if !ok {
		errmap.WriteEscaped(w, errors.New("binding: request is not a model"))
		return
	}
	req := sessions.AppendRequest{}
	if l, ok := sessField(body, "messages").([]any); ok {
		for _, m := range l {
			req.Messages = append(req.Messages, sessionMessage(modelOf(m)))
		}
	}
	req.TurnEnd, _ = sessField(body, "turn_end").(bool)
	if n, ok := int64Value(sessField(body, "acked_thought")); ok {
		req.AckedThought = &n
	}
	if o := modelOf(sessField(body, "session")); o != nil {
		opts := &sessions.Options{Settings: settingFields(o)}
		if id, ok := sessField(o, "document_id").(string); ok {
			opts.DocumentID = &id
		}
		if md, ok := plainValue(sessField(o, "metadata")).(*pyjson.OrderedMap); ok {
			opts.Metadata = md
		}
		req.Session = opts
	}
	if st := modelOf(sessField(body, "state")); st != nil {
		state := &sessions.State{}
		if l, ok := sessField(st, "files").([]any); ok {
			files := []sessions.FileChange{}
			for _, f := range l {
				fm := modelOf(f)
				added, _ := int64Value(sessField(fm, "added"))
				removed, _ := int64Value(sessField(fm, "removed"))
				files = append(files, sessions.FileChange{Path: fieldString(fm, "path"), Added: int(added), Removed: int(removed)})
			}
			state.Files = &files
		}
		if q, ok := sessField(st, "thought_query").(string); ok {
			state.ThoughtQuery = &q
		}
		req.State = state
	}
	out, err := s.Sessions().Append(r.Context(), RequestContext(r), bankID, sessionID, req)
	if err != nil {
		WriteError(w, err, sessionWhere(b, ""))
		return
	}
	writeModel(w, out.Response())
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	start, end, ok := dateWindow(w, b)
	if !ok {
		return
	}
	q := sessions.ListQuery{Limit: intArg(b.Values["limit"], 50).Int64(), Offset: intArg(b.Values["offset"], 0).Int64(),
		Start: start, End: end}
	if v, ok := b.Values["q"].(string); ok {
		q.Q = &v
	}
	out, err := s.Sessions().List(r.Context(), RequestContext(r), bankID, q)
	if err != nil {
		WriteError(w, err, sessionWhere(b, ""))
		return
	}
	writeModel(w, *out)
}

func queryTime(v any) *time.Time {
	d, ok := v.(binding.DateTime)
	if !ok {
		return nil
	}
	t := d.T.UTC()
	return &t
}

func (s *Server) searchSessions(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	q := sessions.TurnSearch{Limit: intArg(b.Values["limit"], 25).Int64(), SessionIDs: stringList(b.Values["session_ids"]),
		Start: queryTime(b.Values["start_date"]), End: queryTime(b.Values["end_date"])}
	q.Query, _ = b.Values["q"].(string)
	if role, ok := b.Values["role"].(string); ok {
		q.Role = &role
	}
	hits, more, err := s.Sessions().Search(r.Context(), RequestContext(r), bankID, q)
	if err != nil {
		WriteError(w, err, sessionWhere(b, "/search"))
		return
	}
	out := apiresp.SessionSearchResponse{Hits: []apiresp.SessionSearchHit{}, More: more}
	for i := range hits {
		out.Hits = append(out.Hits, hits[i].Response())
	}
	writeModel(w, out)
}

func (s *Server) sessionActivity(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	q := sessions.ActivityQuery{Role: "user", Start: queryTime(b.Values["start_date"]), End: queryTime(b.Values["end_date"]),
		BucketMinutes: int(intArg(b.Values["bucket_minutes"], 5).Int64())}
	if id, ok := b.Values["session_id"].(string); ok {
		q.SessionID = &id
	}
	if role, ok := b.Values["role"].(string); ok {
		q.Role = role
	}
	if q.Role == "any" {
		q.Role = ""
	}
	out, err := s.Sessions().Activity(r.Context(), RequestContext(r), bankID, q)
	if err != nil {
		writeSessionError(w, err, sessionWhere(b, "/activity"))
		return
	}
	writeModel(w, *out)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	sessionID, _ := b.Values["session_id"].(string)
	d, err := s.Sessions().Get(r.Context(), RequestContext(r), bankID, sessionID)
	if err != nil {
		writeSessionError(w, err, sessionWhere(b, ""))
		return
	}
	writeModel(w, *d)
}

func (s *Server) sessionTurns(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	sessionID, _ := b.Values["session_id"].(string)
	var toSeq *int64
	if n, ok := int64Value(b.Values["to_seq"]); ok {
		toSeq = &n
	}
	turns, more, err := s.Sessions().ReadTurns(r.Context(), RequestContext(r), bankID, sessionID,
		intArg(b.Values["from_seq"], 1).Int64(), toSeq, intArg(b.Values["limit"], 100).Int64())
	if err != nil {
		writeSessionError(w, err, sessionWhere(b, "/turns"))
		return
	}
	out := apiresp.SessionTurnsResponse{Items: []apiresp.Any{}, More: more}
	for _, t := range turns {
		out.Items = append(out.Items, apiresp.Any{V: t.Response()})
	}
	writeModel(w, out)
}

func (s *Server) updateSession(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	sessionID, _ := b.Values["session_id"].(string)
	body, ok := b.Model("request")
	if !ok {
		errmap.WriteEscaped(w, errors.New("binding: request is not a model"))
		return
	}
	sum, err := s.Sessions().Update(r.Context(), RequestContext(r), bankID, sessionID, settingFields(body))
	if err != nil {
		writeSessionError(w, err, sessionWhere(b, ""))
		return
	}
	writeModel(w, *sum)
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	sessionID, _ := b.Values["session_id"].(string)
	if err := s.Sessions().Delete(r.Context(), RequestContext(r), bankID, sessionID); err != nil {
		writeSessionError(w, err, sessionWhere(b, ""))
		return
	}
	msg := fmt.Sprintf("Session '%s' deleted", sessionID)
	writeModel(w, apiresp.DeleteResponse{Success: true, Message: &msg})
}

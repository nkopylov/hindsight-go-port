package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
)

// The session service's limits (engine/sessions/service.py).
const (
	SyncTask            = "session_sync"
	maxRounds           = 4
	checkingStale       = 300 * time.Second
	saveAtTurns         = 600
	resendTurnsKept     = 200
	saveMaxTurns        = 2000
	recentChecks        = 200
	inheritMinGoalChars = 40
	defaultSaveContext  = "conversation between a user and an assistant: user turns are the user's words and decisions, assistant turns are the assistant's. When an assistant turn says something is done or works, record it as the assistant's claim, not as an established fact."
	actionTargetCap     = 100
)

// Verdicts are the Verdict literals, in their declared order.
var Verdicts = []string{"used", "known", "all_clear", "outdated"}

var (
	actionTargetKeys = []string{"file_path", "path", "notebook_path", "command", "cmd", "pattern", "query", "url", "name", "id"}
	noteSearchRE     = pyre.MustCompile(`#?(\d+)`)
)

// ErrSessionNotFound is SessionNotFoundError.
var ErrSessionNotFound = errors.New("sessions: session not found")

// Service is SessionService over the Postgres turn store.
type Service struct {
	e      *engine.Engine
	banks  *banks.Service
	retain *entry.Service
	// Reflect, Units and Chunks are what the memory check reads; a check without Reflect fails.
	Reflect Reflector
	Units   UnitReader
	Chunks  ChunkReader
}

// New returns the session service; retain submits the saves.
func New(e *engine.Engine, b *banks.Service, retain *entry.Service) *Service {
	return &Service{e: e, banks: b, retain: retain}
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	st := &s.e.Config.Static
	return s.e.Pool.AcquireWithRetry(ctx, time.Duration(st.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func (s *Service) now() time.Time { return s.e.Clock.Now().UTC().Truncate(time.Microsecond) }

// Message is one SessionMessage, its content already read (_text_of).
type Message struct {
	ID         string
	Role       string
	Content    string
	Timestamp  *time.Time
	ToolCalls  []ToolCall
	ModelCall  *pyjson.OrderedMap
	ToolCallID *string
	IsError    bool
}

// Options is SessionOptions: the settings fields it sets, and its document id and metadata.
type Options struct {
	DocumentID *string
	Metadata   *pyjson.OrderedMap
	Settings   *pyjson.OrderedMap
}

// State is SessionState.
type State struct {
	Files        *[]FileChange
	ThoughtQuery *string
}

// AppendRequest is SessionAppendRequest.
type AppendRequest struct {
	Messages     []Message
	TurnEnd      bool
	Session      *Options
	AckedThought *int64
	State        *State
}

// TextOf is _text_of over a string content (a list's text parts already joined by "\n").
func TextOf(content string) string { return pyfmt.Slice(content, 0, MaxEventText) }

func arguments(raw any) *pyjson.OrderedMap {
	if m, ok := raw.(*pyjson.OrderedMap); ok {
		return m
	}
	str, _ := raw.(string)
	if v, err := pyjson.LoadsString(str); err == nil {
		if m, ok := v.(*pyjson.OrderedMap); ok {
			return m
		}
	}
	m := pyjson.NewOrderedMap()
	m.Set("arguments", pyfmt.Slice(str, 0, MaxEventText))
	return m
}

func eventsOf(m *Message) []Event {
	text := m.Content
	if m.Role == "tool" {
		id := ""
		if m.ToolCallID != nil {
			id = *m.ToolCallID
		}
		return []Event{{Kind: "tool_result", Role: "tool", CallID: id, Text: text, IsError: m.IsError}}
	}
	var out []Event
	if pyfmt.Strip(text) != "" {
		out = append(out, Event{Kind: "message", Role: m.Role, Text: text})
	}
	for _, c := range m.ToolCalls {
		out = append(out, Event{Kind: "tool_call", Role: "assistant", Tool: c.Name, CallID: c.ID, Input: arguments(c.Arguments)})
	}
	return out
}

func sanitizeEvent(e Event) Event {
	e.Text, e.CallID, e.Tool = llm.SanitizeText(e.Text), llm.SanitizeText(e.CallID), llm.SanitizeText(e.Tool)
	if e.Input != nil {
		e.Input, _ = llm.SanitizeValue(e.Input).(*pyjson.OrderedMap)
	}
	return e
}

// DefaultDocumentID is default_document_id.
func DefaultDocumentID(sessionID string) string { return "session:" + sessionID }

func (s *Service) saveDue(turnsSinceSave, unsaved int64) bool {
	return turnsSinceSave >= int64(s.e.Config.Static.SessionSaveEveryTurns) || unsaved >= saveAtTurns
}

func (s *Service) checking(pending bool, since *time.Time) bool {
	if pending {
		return true
	}
	return since != nil && s.e.Clock.Now().Sub(*since) < checkingStale
}

func actionLine(tool string, data *pyjson.OrderedMap) string {
	target := ""
	for _, k := range actionTargetKeys {
		if v, ok := get(data, k).(string); ok && pyfmt.Strip(v) != "" {
			target = strings.Split(pyfmt.Strip(v), "\n")[0]
			break
		}
	}
	if pyfmt.Len(target) > actionTargetCap {
		target = pyfmt.Slice(target, 0, actionTargetCap) + "…"
	}
	return pyfmt.Strip(tool + " " + target)
}

// turnOf is _turn_of: nil for a system message.
func turnOf(m *Message, seq int64, at time.Time) *Turn {
	if m.Role == "system" {
		return nil
	}
	when := at
	if m.Timestamp != nil && m.Timestamp.Before(at) {
		when = m.Timestamp.UTC()
	}
	t := &Turn{Seq: seq, ID: llm.SanitizeText(m.ID), At: when, Content: llm.SanitizeText(m.Content), Role: m.Role}
	if m.Role == "assistant" {
		for _, c := range m.ToolCalls {
			t.ToolCalls = append(t.ToolCalls, ToolCall{ID: llm.SanitizeText(c.ID), Type: c.Type,
				Name: llm.SanitizeText(c.Name), Arguments: llm.SanitizeValue(c.Arguments)})
		}
		if m.ModelCall != nil {
			t.ModelCall, _ = llm.SanitizeValue(m.ModelCall).(*pyjson.OrderedMap)
		}
	}
	if m.Role == "tool" {
		if m.ToolCallID != nil {
			t.ToolCallID = llm.SanitizeText(*m.ToolCallID)
		}
		t.IsError = m.IsError
	}
	return t
}

// savedLines is _saved_lines.
func savedLines(t *Turn) []SavedTurn {
	at := isoformat(t.At)
	if t.Role == "tool" {
		return nil
	}
	text := t.Content
	if t.Role == "assistant" {
		text = withoutNoteLines(text)
	}
	var out []SavedTurn
	if pyfmt.Strip(text) != "" {
		out = append(out, SavedTurn{Role: t.Role, Content: text, Timestamp: at})
	}
	if t.Role == "assistant" {
		for _, c := range t.ToolCalls {
			out = append(out, SavedTurn{Role: "action", Content: actionLine(c.Name, arguments(c.Arguments)), Timestamp: at})
		}
	}
	return out
}

// pydJSON is model_dump_json(exclude_none=True) of an apiresp model.
func pydJSON(v apiresp.Appender) string {
	b, err := v.AppendJSON(nil)
	if err != nil {
		panic(err)
	}
	m, err := pyjson.Loads(b)
	if err != nil {
		panic(err)
	}
	return compactJSON(dropNulls(m))
}

func dropNulls(v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			if e != nil {
				out.Set(k, dropNulls(e))
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = dropNulls(e)
		}
		return out
	}
	return v
}

func parseJSON(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return nil
	}
	return v
}

func objOf(raw []byte) *pyjson.OrderedMap {
	if m, ok := parseJSON(raw).(*pyjson.OrderedMap); ok {
		return m
	}
	return pyjson.NewOrderedMap()
}

func counts(raw []byte) *pyjson.OrderedMap { return objOf(raw) }

func pydTime(t time.Time) apiresp.PydanticTime { return apiresp.PydanticTime{Time: t.UTC()} }

func ptrInt(n int64) *int {
	if n == 0 {
		return nil
	}
	v := int(n)
	return &v
}

func (s *Service) settingsDefaults(ctx context.Context, bankID string) (Settings, error) {
	r, err := s.e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return Settings{}, err
	}
	b := func(k string) bool { v, _ := r.Get(k).(bool); return v }
	return Settings{Document: b("session_document"), Thoughts: b("session_thoughts"),
		DropSavedTurns: b("session_drop_saved_turns"), IndexToolOutput: b("session_index_tool_output")}, nil
}

// AppendResult is SessionAppendResponse.
type AppendResult struct {
	Thoughts []apiresp.SessionThought
	Checking bool
}

// Response is the result as the API returns it.
func (r *AppendResult) Response() apiresp.SessionAppendResponse {
	t := r.Thoughts
	if t == nil {
		t = []apiresp.SessionThought{}
	}
	return apiresp.SessionAppendResponse{Thoughts: t, Checking: r.Checking}
}

func thoughtsAfter(notes []*apiresp.ThoughtLog, after int64) []apiresp.SessionThought {
	var out []apiresp.SessionThought
	for _, n := range notes {
		if int64(n.Seq) > after {
			out = append(out, apiresp.SessionThought{Seq: n.Seq, Number: n.Number, Text: n.Text, Source: n.Source})
		}
	}
	return out
}

func scanThoughts(rows pgx.Rows) ([]*apiresp.ThoughtLog, error) {
	defer rows.Close()
	var out []*apiresp.ThoughtLog
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var n apiresp.ThoughtLog
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, err
		}
		out = append(out, &n)
	}
	return out, rows.Err()
}

func (s *Service) thoughts(ctx context.Context, c *tx.Conn, bankID, sessionID string, after int64, lock bool) ([]*apiresp.ThoughtLog, error) {
	q := `SELECT thought FROM ` + s.table(ctx, "session_moments") +
		` WHERE bank_id = $1 AND session_id = $2 AND thought_seq > $3 ORDER BY thought_seq`
	if lock {
		q += " FOR UPDATE"
	}
	rows, err := c.Query(ctx, q, bankID, sessionID, after)
	if err != nil {
		return nil, err
	}
	return scanThoughts(rows)
}

// thoughtsNumbered is _thoughts_numbered: thoughts by bank-wide number, one session's or (nil) the bank's.
func (s *Service) thoughtsNumbered(ctx context.Context, c *tx.Conn, bankID string, numbers []int, sessionID *string) ([]*apiresp.ThoughtLog, error) {
	if len(numbers) == 0 {
		return nil, nil
	}
	marks := make([]string, len(numbers))
	args := []any{bankID}
	for i, n := range numbers {
		marks[i] = fmt.Sprintf("$%d", i+2)
		args = append(args, n)
	}
	where := fmt.Sprintf("bank_id = $1 AND thought_number IN (%s)", strings.Join(marks, ", "))
	if sessionID != nil {
		args = append(args, *sessionID)
		where += fmt.Sprintf(" AND session_id = $%d", len(args))
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`SELECT thought FROM %s WHERE %s`, s.table(ctx, "session_moments"), where), args...)
	if err != nil {
		return nil, err
	}
	return scanThoughts(rows)
}

func (s *Service) saveThoughts(ctx context.Context, c *tx.Conn, bankID, sessionID string, notes []*apiresp.ThoughtLog) error {
	for _, n := range notes {
		if _, err := c.Exec(ctx, `UPDATE `+s.table(ctx, "session_moments")+` SET thought = $4::jsonb
            WHERE bank_id = $1 AND session_id = $2 AND thought_seq = $3`, bankID, sessionID, n.Seq, pydJSON(n)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) recentMoments(ctx context.Context, c *tx.Conn, bankID, sessionID string) ([]apiresp.MomentRecord, error) {
	rows, err := c.Query(ctx, fmt.Sprintf(`SELECT record FROM %s WHERE bank_id = $1 AND session_id = $2 ORDER BY seq DESC LIMIT %d`,
		s.table(ctx, "session_moments"), recentChecks), bankID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []apiresp.MomentRecord
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var m apiresp.MomentRecord
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	slices.Reverse(out)
	return out, rows.Err()
}

// record is _record: each outcome's count, and one session_moments row each (note on the last).
func (s *Service) record(ctx context.Context, c *tx.Conn, bankID, sessionID string, records []apiresp.MomentRecord, note *apiresp.ThoughtLog) error {
	sessions := s.table(ctx, "sessions")
	var raw []byte
	if err := c.QueryRow(ctx, `SELECT outcomes FROM `+sessions+` WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID).Scan(&raw); err != nil {
		return err
	}
	outcomes := counts(raw)
	for _, r := range records {
		outcomes.Set(r.Outcome, int64(intOf(get(outcomes, r.Outcome))+1))
	}
	out, _ := pyjson.Dumps(outcomes, pyjson.Options{})
	if _, err := c.Exec(ctx, `UPDATE `+sessions+` SET outcomes = $3::jsonb WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID, out); err != nil {
		return err
	}
	if len(records) == 0 {
		return nil
	}
	moments := s.table(ctx, "session_moments")
	var last *int64
	if err := c.QueryRow(ctx, `SELECT MAX(seq) FROM `+moments+` WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID).Scan(&last); err != nil {
		return err
	}
	base := int64(0)
	if last != nil {
		base = *last
	}
	for i, r := range records {
		var seq, number, thought any
		if n := note; n != nil && i == len(records)-1 {
			seq, number, thought = n.Seq, n.Number, pydJSON(n)
		}
		if _, err := c.Exec(ctx, `INSERT INTO `+moments+`
                (bank_id, session_id, seq, at, thought_seq, thought_number, record, thought)
            VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb)`, bankID, sessionID, base+int64(i)+1, r.At.Time, seq, number, pydJSON(r), thought); err != nil {
			return err
		}
	}
	return nil
}

func momentRecord(at, seenAt time.Time, trigger, text string, seq, fromSeq int64, outcome string) apiresp.MomentRecord {
	seen := pydTime(seenAt)
	steps := MomentSteps(trigger, text)
	return apiresp.MomentRecord{At: pydTime(at), SeenAt: &seen, Trigger: trigger, Moment: MomentLabel(trigger, text),
		Steps: &steps, TurnSeq: ptrInt(seq), FromSeq: ptrInt(fromSeq), Outcome: outcome}
}

func parseIso(s string, def time.Time) time.Time {
	if s == "" {
		return def
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	return def
}

// applyFeedback is _apply_feedback.
func applyFeedback(state *WatchState, verdicts *pyjson.OrderedMap, notes []*apiresp.ThoughtLog, feedback map[int]Feedback, order []int) {
	byNumber := map[int]*apiresp.ThoughtLog{}
	for _, n := range notes {
		byNumber[n.Number] = n
	}
	for _, number := range order {
		fb := feedback[number]
		note := byNumber[number]
		if note == nil || (note.Feedback != nil && note.Feedback.Verdict == "used") {
			continue
		}
		before := note.Feedback
		note.Feedback = &apiresp.ThoughtFeedback{Verdict: fb.Verdict, Reason: fb.Reason}
		if before != nil {
			verdicts.Set(before.Verdict, int64(max(0, intOf(get(verdicts, before.Verdict))-1)))
		}
		verdicts.Set(fb.Verdict, int64(intOf(get(verdicts, fb.Verdict))+1))
		if fb.Verdict == "used" {
			state.SetAside = slices.DeleteFunc(state.SetAside, func(x int) bool { return x == note.Number })
			state.FoundWrong = slices.DeleteFunc(state.FoundWrong, func(x int) bool { return x == note.Number })
			continue
		}
		if before == nil {
			state.SetAside = lastN(append(state.SetAside, note.Number), SetAsideKept)
		}
		if fb.Verdict == "outdated" && !slices.Contains(state.FoundWrong, note.Number) {
			state.FoundWrong = lastN(append(state.FoundWrong, note.Number), SetAsideKept)
		}
	}
}

func uniqueInts(l []int) []int {
	var out []int
	for _, x := range l {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// inherit is _inherit: what the last runs of the same request set aside.
func (s *Service) inherit(ctx context.Context, c *tx.Conn, bankID, sessionID string, settings Settings, state *WatchState) error {
	if !settings.Thoughts || state.Inherited || pyfmt.Len(state.Goal) < inheritMinGoalChars {
		return nil
	}
	state.Inherited = true
	rows, err := c.Query(ctx, `SELECT watch_state->'set_aside' AS set_aside, watch_state->'found_wrong' AS found_wrong,
               verdicts->>'used' AS used
            FROM `+s.table(ctx, "sessions")+`
            WHERE bank_id = $1 AND session_id <> $2
              AND regexp_replace(watch_state->>'goal', '[0-9]+', '#', 'g') = regexp_replace($3, '[0-9]+', '#', 'g')
            ORDER BY updated_at DESC LIMIT 5`, bankID, sessionID, state.Goal)
	if err != nil {
		return err
	}
	defer rows.Close()
	var taken, wrong []int
	for rows.Next() {
		var aside, found []byte
		var used *string
		if err := rows.Scan(&aside, &found, &used); err != nil {
			return err
		}
		n := 0
		if used != nil {
			n, _ = strconv.Atoi(*used)
		}
		if n == 0 {
			taken = append(taken, intsOf(parseJSON(aside))...)
		}
		wrong = append(wrong, intsOf(parseJSON(found))...)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	state.SetAside = lastN(uniqueInts(append(state.SetAside, taken...)), SetAsideKept)
	state.FoundWrong = lastN(uniqueInts(append(state.FoundWrong, wrong...)), SetAsideKept)
	state.SetAside = lastN(uniqueInts(append(state.SetAside, wrong...)), SetAsideKept)
	return nil
}

type appended struct {
	fresh          int
	turns          int
	settings       Settings
	pending        bool
	lastSeq        int64
	savedSeq       int64
	turnsSinceSave int64
	out            []apiresp.SessionThought
	checking       bool
}

// Append is append: store the new messages as turns, follow them with the watcher, hand back thoughts.
func (s *Service) Append(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string, req AppendRequest) (*AppendResult, error) {
	ctx, err := s.e.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	opts := req.Session
	if len(req.Messages) == 0 && !req.TurnEnd && opts == nil && req.State == nil {
		return s.poll(ctx, bankID, sessionID, req.AckedThought)
	}
	defaults, err := s.settingsDefaults(ctx, bankID)
	if err != nil {
		return nil, err
	}
	var optFields *pyjson.OrderedMap
	documentID := DefaultDocumentID(sessionID)
	optMeta := pyjson.NewOrderedMap()
	if opts != nil {
		optFields = opts.Settings
		if opts.DocumentID != nil && *opts.DocumentID != "" {
			documentID = *opts.DocumentID
		}
		if opts.Metadata != nil {
			optMeta = opts.Metadata
		}
	}
	var done *appended
	var created bool
	err = s.e.Pool.RetryTx(ctx, func(ctx context.Context, c *tx.Conn) error {
		var err error
		if created, err = s.banks.EnsureBankExists(ctx, rc, bankID, c); err != nil {
			return err
		}
		done, err = s.write(ctx, c, bankID, sessionID, req, defaults.Merge(optFields), optFields, documentID, optMeta)
		return err
	})
	if err != nil {
		return nil, err
	}
	if created {
		s.banks.ApplyDefaultTemplate(ctx, rc, bankID)
	}
	moment := done.fresh > 0 && done.settings.Thoughts && done.pending
	unsaved := done.lastSeq - done.savedSeq
	due := s.saveDue(done.turnsSinceSave, unsaved)
	if moment || (done.settings.Document && unsaved != 0 && (done.turns > 0 || due)) {
		s.queueSync(ctx, bankID, sessionID, moment || (done.settings.Document && due))
	}
	return &AppendResult{Thoughts: done.out, Checking: done.checking}, nil
}

func (s *Service) write(ctx context.Context, c *tx.Conn, bankID, sessionID string, req AppendRequest, initial Settings,
	optFields *pyjson.OrderedMap, documentID string, optMeta *pyjson.OrderedMap) (*appended, error) {
	sessions := s.table(ctx, "sessions")
	meta, _ := pyjson.Dumps(optMeta, pyjson.Options{})
	if _, err := c.Exec(ctx, `INSERT INTO `+sessions+` (bank_id, session_id, document_id, settings, metadata)
            VALUES ($1, $2, $3, $4::jsonb, $5::jsonb) ON CONFLICT DO NOTHING`,
		bankID, sessionID, documentID, initial.JSON(), meta); err != nil {
		return nil, err
	}
	var settingsRaw, metaRaw, stateRaw, verdictsRaw []byte
	var requestFile, lastTurnEnd *string
	var acked, turnsSinceSave, lastSeq, savedSeq int64
	var checkingSince *time.Time
	if err := c.QueryRow(ctx, `SELECT settings, metadata, watch_state, request_file, verdicts, acked_thought, checking_since,
               last_turn_end, turns_since_save, last_seq, saved_seq
            FROM `+sessions+` WHERE bank_id = $1 AND session_id = $2 FOR UPDATE`, bankID, sessionID).Scan(
		&settingsRaw, &metaRaw, &stateRaw, &requestFile, &verdictsRaw, &acked, &checkingSince,
		&lastTurnEnd, &turnsSinceSave, &lastSeq, &savedSeq); err != nil {
		return nil, err
	}
	settings := ParseSettings(parseJSON(settingsRaw), DefaultSettings()).Merge(optFields)
	metadata := objOf(metaRaw)
	for k, v := range optMeta.All() {
		metadata.Set(k, v)
	}
	state := ParseWatchState(parseJSON(stateRaw))
	if requestFile != nil {
		state.RequestFile = *requestFile
	}
	loadedFile := state.RequestFile
	loadedState := state.JSON()
	at := s.now()
	atIso := isoformat(at)

	msgIDs := make([]string, len(req.Messages))
	for i, m := range req.Messages {
		msgIDs[i] = m.ID
	}
	seen, err := s.storedIDs(ctx, c, bankID, sessionID, msgIDs)
	if err != nil {
		return nil, err
	}
	var fresh []*Message
	for i := range req.Messages {
		m := &req.Messages[i]
		if !seen[m.ID] {
			seen[m.ID] = true
			fresh = append(fresh, m)
		}
	}
	feedback := map[int]Feedback{}
	var order []int
	var passed []Passed
	var turns []*Turn
	for _, m := range fresh {
		if t := turnOf(m, lastSeq+1, at); t != nil {
			lastSeq++
			turns = append(turns, t)
		}
		for _, raw := range eventsOf(m) {
			ev := sanitizeEvent(raw)
			if settings.Thoughts {
				if st := StepOf(ev); st != nil {
					passed = append(passed, ReadStep(state, st, lastSeq, atIso)...)
				}
			}
			if ev.Kind == "message" && ev.Role == "assistant" {
				fbs, named := feedbackOf(ev.Text)
				for _, n := range named {
					if _, ok := feedback[n]; !ok {
						order = append(order, n)
						feedback[n] = fbs[n]
					} else if fbs[n].Verdict == "used" {
						feedback[n] = fbs[n]
					}
				}
			}
		}
	}
	if err := s.appendTurns(ctx, c, bankID, sessionID, turns, settings.IndexToolOutput); err != nil {
		return nil, err
	}
	if settings.Thoughts && req.State != nil && req.State.Files != nil {
		ReadFiles(state, *req.State.Files)
	}
	if settings.Thoughts && req.State != nil && req.State.ThoughtQuery != nil {
		state.ThoughtQuery = *req.State.ThoughtQuery
	}
	if req.TurnEnd {
		var ended *string
		if len(req.Messages) > 0 {
			ended = &req.Messages[len(req.Messages)-1].ID
		} else {
			if ended, err = s.messageIDAt(ctx, c, bankID, sessionID, lastSeq); err != nil {
				return nil, err
			}
			if ended == nil {
				ended = lastTurnEnd
			}
		}
		if !sameStr(ended, lastTurnEnd) {
			lastTurnEnd = ended
			turnsSinceSave++
			if settings.Thoughts {
				passed = append(passed, ReadStep(state, &Step{Kind: "end"}, lastSeq, atIso)...)
			}
		}
	}
	judged, err := s.thoughtsNumbered(ctx, c, bankID, order, &sessionID)
	if err != nil {
		return nil, err
	}
	verdicts := counts(verdictsRaw)
	applyFeedback(state, verdicts, judged, feedback, order)
	if err := s.saveThoughts(ctx, c, bankID, sessionID, judged); err != nil {
		return nil, err
	}
	if err := s.inherit(ctx, c, bankID, sessionID, settings, state); err != nil {
		return nil, err
	}
	if req.AckedThought != nil && *req.AckedThought > acked {
		acked = *req.AckedThought
	}
	waiting, err := s.thoughts(ctx, c, bankID, sessionID, acked, false)
	if err != nil {
		return nil, err
	}
	out := thoughtsAfter(waiting, acked)
	var handed []*apiresp.ThoughtLog
	for _, n := range waiting {
		if n.DeliveredAt == nil {
			d := pydTime(at)
			n.DeliveredAt = &d
			handed = append(handed, n)
		}
	}
	if err := s.saveThoughts(ctx, c, bankID, sessionID, handed); err != nil {
		return nil, err
	}
	b2i := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	stateJSON := state.JSON()
	var newFile *string
	if state.RequestFile != "" {
		newFile = &state.RequestFile
	}
	metaJSON, _ := pyjson.Dumps(metadata, pyjson.Options{})
	verdictsJSON, _ := pyjson.Dumps(verdicts, pyjson.Options{})
	if _, err := c.Exec(ctx, `UPDATE `+sessions+`
            SET watch_state = CASE WHEN $7 = 1 THEN $3::jsonb ELSE watch_state END,
                settings = $4::jsonb, metadata = $5::jsonb, last_seq = $6,
                request_file = CASE WHEN $8 = 1 THEN $15 ELSE request_file END,
                message_count = message_count + $9, acked_thought = $10,
                verdicts = $11::jsonb, turns_since_save = $12, last_turn_end = $13,
                last_event_at = CASE WHEN $9 > 0 THEN now() ELSE last_event_at END,
                pending_since = CASE WHEN $14 = 1 THEN COALESCE(pending_since, now()) ELSE NULL END,
                updated_at = now()
            WHERE bank_id = $1 AND session_id = $2`,
		bankID, sessionID, stateJSON, settings.JSON(), metaJSON, lastSeq, b2i(stateJSON != loadedState),
		b2i(state.RequestFile != loadedFile), len(fresh), acked, verdictsJSON, turnsSinceSave, lastTurnEnd,
		b2i(state.Pending != nil), newFile); err != nil {
		return nil, err
	}
	if len(passed) > 0 {
		records := make([]apiresp.MomentRecord, len(passed))
		for i, p := range passed {
			records[i] = momentRecord(at, parseIso(p.At, at), p.Trigger, p.Text, p.Seq, p.FromSeq, "not checked: "+p.Reason)
		}
		if err := s.record(ctx, c, bankID, sessionID, records, nil); err != nil {
			return nil, err
		}
	}
	return &appended{fresh: len(fresh), turns: len(turns), settings: settings, pending: state.Pending != nil,
		lastSeq: lastSeq, savedSeq: savedSeq, turnsSinceSave: turnsSinceSave, out: out,
		checking: settings.Thoughts && s.checking(state.Pending != nil, checkingSince)}, nil
}

func sameStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// poll is _poll: an append with nothing in it.
func (s *Service) poll(ctx context.Context, bankID, sessionID string, ack *int64) (*AppendResult, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	sessions := s.table(ctx, "sessions")
	var acked int64
	var settingsRaw, pendingRaw []byte
	var checkingSince *time.Time
	err = c.QueryRow(ctx, `SELECT acked_thought, settings, watch_state->'pending' AS pending, checking_since
        FROM `+sessions+` WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID).Scan(&acked, &settingsRaw, &pendingRaw, &checkingSince)
	if errors.Is(err, pgx.ErrNoRows) {
		return &AppendResult{}, nil
	}
	if err != nil {
		return nil, err
	}
	stored := acked
	if ack != nil && *ack > acked {
		acked = *ack
	}
	notes, err := s.thoughts(ctx, c.Conn, bankID, sessionID, acked, false)
	if err != nil {
		return nil, err
	}
	undelivered := slices.ContainsFunc(notes, func(n *apiresp.ThoughtLog) bool { return n.DeliveredAt == nil })
	if acked != stored || undelivered {
		err = c.Transaction(ctx, func(ctx context.Context) error {
			var err error
			if notes, err = s.thoughts(ctx, c.Conn, bankID, sessionID, acked, true); err != nil {
				return err
			}
			var handed []*apiresp.ThoughtLog
			at := pydTime(s.now())
			for _, n := range notes {
				if n.DeliveredAt == nil {
					n.DeliveredAt = &at
					handed = append(handed, n)
				}
			}
			if err := s.saveThoughts(ctx, c.Conn, bankID, sessionID, handed); err != nil {
				return err
			}
			_, err = c.Exec(ctx, `UPDATE `+sessions+` SET acked_thought = GREATEST(acked_thought, $3)
                WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID, acked)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	settings := ParseSettings(parseJSON(settingsRaw), DefaultSettings())
	pending := parseJSON(pendingRaw) != nil
	return &AppendResult{Thoughts: thoughtsAfter(notes, acked), Checking: settings.Thoughts && s.checking(pending, checkingSince)}, nil
}

// queueSync is _queue_sync; a failure is logged, never returned.
func (s *Service) queueSync(ctx context.Context, bankID, sessionID string, now bool) {
	payload := pyjson.NewOrderedMap()
	payload.Set("session_id", sessionID)
	key, serial := "session_id", "session:"+sessionID
	if _, err := submit.Submit(ctx, s.e, submit.Request{BankID: bankID, OperationType: SyncTask, TaskType: SyncTask,
		TaskPayload: payload, DedupeInFlightPayloadKey: &key, DedupeInFlightPendingOnly: true, SerializationKey: &serial}); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("could not queue %s for %s/%s: %v", SyncTask, bankID, sessionID, err))
	}
	if !now {
		return
	}
	c, err := s.acquire(ctx)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("could not move %s for %s/%s to now: %v", SyncTask, bankID, sessionID, err))
		return
	}
	defer c.Release()
	if _, err := c.Exec(ctx, `UPDATE `+s.table(ctx, "async_operations")+` SET next_retry_at = NULL
        WHERE bank_id = $1 AND operation_type = '`+SyncTask+`' AND status = 'pending'
          AND task_payload->>'session_id' = $2 AND next_retry_at IS NOT NULL`, bankID, sessionID); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("could not move %s for %s/%s to now: %v", SyncTask, bankID, sessionID, err))
	}
}

// RunSync is run_sync: check the session's settled moments, then save it when due. What is left
// parks the operation (a tasks.DeferOperation) until the earliest wait.
func (s *Service) RunSync(ctx context.Context, bankID, sessionID string) error {
	rc := &engine.RequestContext{Internal: true}
	settle, err := s.runChecks(ctx, rc, bankID, sessionID)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("session checks failed for %s/%s: %v", bankID, sessionID, err))
		settle = nil
	}
	save, err := s.save(ctx, rc, bankID, sessionID)
	if err != nil {
		return err
	}
	var wake *time.Time
	for _, w := range []*time.Time{settle, save} {
		if w != nil && (wake == nil || w.Before(*wake)) {
			wake = w
		}
	}
	if wake != nil {
		return &tasks.DeferOperation{At: *wake, Reason: "waiting for the session to settle or go idle"}
	}
	return nil
}

func (s *Service) runChecks(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string) (*time.Time, error) {
	st := &s.e.Config.Static
	for range maxRounds {
		var moment *Moment
		var state *WatchState
		var skip string
		var settle *time.Time
		err := s.e.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
			sessions := s.table(ctx, "sessions")
			var stateRaw []byte
			var requestFile *string
			var pendingSince, lastEventAt *time.Time
			var dbNow time.Time
			err := c.QueryRow(ctx, `SELECT watch_state, request_file, pending_since, last_event_at, now() AS db_now
                FROM `+sessions+` WHERE bank_id = $1 AND session_id = $2 FOR UPDATE`, bankID, sessionID).Scan(
				&stateRaw, &requestFile, &pendingSince, &lastEventAt, &dbNow)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			state = ParseWatchState(parseJSON(stateRaw))
			if requestFile != nil {
				state.RequestFile = *requestFile
			}
			if pendingSince != nil && lastEventAt != nil {
				at := lastEventAt.Add(time.Duration(st.SessionCheckQuietMs) * time.Millisecond)
				if w := pendingSince.Add(time.Duration(st.SessionCheckMaxWaitMs) * time.Millisecond); w.Before(at) {
					at = w
				}
				if at.After(dbNow) {
					settle = &at
				}
			}
			if state.Pending != nil && settle != nil {
				return nil
			}
			settle = nil
			moment = TakeMoment(state)
			if moment != nil {
				skip = SkipReason(state, moment)
			}
			var checking any
			if moment != nil && skip == "" {
				checking = s.now()
			}
			if _, err := c.Exec(ctx, `UPDATE `+sessions+` SET watch_state = $3::jsonb, checking_since = $4, pending_since = NULL
                WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID, state.JSON(), checking); err != nil {
				return err
			}
			if moment == nil || skip == "" {
				return nil
			}
			now := s.now()
			return s.record(ctx, c, bankID, sessionID, []apiresp.MomentRecord{momentRecord(now, parseIso(moment.SeenAt, now),
				moment.Trigger, moment.Text, moment.Seq, moment.FromSeq, "skipped: "+skip)}, nil)
		})
		if err != nil {
			return nil, err
		}
		if settle != nil || moment == nil {
			return settle, nil
		}
		if skip != "" {
			continue
		}
		if err := s.check(ctx, rc, bankID, sessionID, moment, state); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

type savePlan struct {
	ToSeq       int64
	OperationID string
}

func (p savePlan) json() string {
	m := pyjson.NewOrderedMap()
	m.Set("to_seq", p.ToSeq)
	m.Set("operation_id", p.OperationID)
	return compactJSON(m)
}

func planOf(raw []byte) *savePlan {
	m, ok := parseJSON(raw).(*pyjson.OrderedMap)
	if !ok || m.Len() == 0 {
		return nil
	}
	id, _ := get(m, "operation_id").(string)
	return &savePlan{ToSeq: int64Of(get(m, "to_seq")), OperationID: id}
}

// save is _save: the turns after saved_seq appended to the session's document, when due.
func (s *Service) save(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string) (*time.Time, error) {
	var plan *savePlan
	var settings Settings
	var documentID string
	var metadata *pyjson.OrderedMap
	var savedSeq int64
	var wait *time.Time
	found := false
	err := s.e.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		sessions := s.table(ctx, "sessions")
		var settingsRaw, metaRaw, planRaw []byte
		var lastSeq, turnsSinceSave int64
		var lastEventAt *time.Time
		var createdAt, dbNow time.Time
		err := c.QueryRow(ctx, `SELECT document_id, settings, metadata, created_at, saved_seq, last_seq, save_plan,
                   turns_since_save, last_event_at, now() AS db_now
            FROM `+sessions+` WHERE bank_id = $1 AND session_id = $2 FOR UPDATE`, bankID, sessionID).Scan(
			&documentID, &settingsRaw, &metaRaw, &createdAt, &savedSeq, &lastSeq, &planRaw, &turnsSinceSave, &lastEventAt, &dbNow)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		settings = ParseSettings(parseJSON(settingsRaw), DefaultSettings())
		metadata = objOf(metaRaw)
		if plan = planOf(planRaw); plan != nil {
			found = true
			return nil
		}
		unsaved := lastSeq - savedSeq
		if !settings.Document || unsaved <= 0 {
			return nil
		}
		if !s.saveDue(turnsSinceSave, unsaved) && lastEventAt != nil {
			idle := lastEventAt.Add(time.Duration(s.e.Config.Static.SessionIdleMs) * time.Millisecond)
			if idle.After(dbNow) {
				wait = &idle
				return nil
			}
		}
		plan = &savePlan{ToSeq: min(lastSeq, savedSeq+saveMaxTurns), OperationID: ids.NewUUID().String()}
		found = true
		_, err = c.Exec(ctx, `UPDATE `+sessions+` SET save_plan = $3::jsonb WHERE bank_id = $1 AND session_id = $2`,
			bankID, sessionID, plan.json())
		return err
	})
	if err != nil || !found {
		return wait, err
	}
	turns, err := s.readTurns(ctx, bankID, sessionID, savedSeq+1, &plan.ToSeq, saveMaxTurns)
	if err != nil {
		return nil, err
	}
	var lines []SavedTurn
	for _, t := range turns {
		lines = append(lines, savedLines(t)...)
	}
	if len(lines) > 0 {
		if err := s.submitSave(ctx, rc, bankID, sessionID, documentID, settings, metadata, savedSeq, plan, lines); err != nil {
			return nil, err
		}
	}
	var left, drop bool
	err = s.e.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		sessions := s.table(ctx, "sessions")
		var planRaw, settingsRaw []byte
		var lastSeq int64
		err := c.QueryRow(ctx, `SELECT save_plan, last_seq, settings FROM `+sessions+`
            WHERE bank_id = $1 AND session_id = $2 FOR UPDATE`, bankID, sessionID).Scan(&planRaw, &lastSeq, &settingsRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if p := planOf(planRaw); p == nil || p.OperationID != plan.OperationID {
			return nil
		}
		if _, err := c.Exec(ctx, `UPDATE `+sessions+` SET saved_seq = $3, turns_since_save = 0, save_plan = NULL
            WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID, plan.ToSeq); err != nil {
			return err
		}
		left = lastSeq > plan.ToSeq
		drop = ParseSettings(parseJSON(settingsRaw), DefaultSettings()).DropSavedTurns
		return nil
	})
	if err != nil {
		return nil, err
	}
	if drop {
		if err := s.dropUpTo(ctx, bankID, sessionID, plan.ToSeq, resendTurnsKept); err != nil {
			return nil, err
		}
	}
	if left {
		now := s.e.Clock.Now()
		return &now, nil
	}
	return nil, nil
}

func (s *Service) submitSave(ctx context.Context, rc *engine.RequestContext, bankID, sessionID, documentID string, settings Settings,
	metadata *pyjson.OrderedMap, savedSeq int64, plan *savePlan, lines []SavedTurn) error {
	if savedSeq == 0 {
		lines = append([]SavedTurn{{Role: "system", Content: "REF-ID: " + documentID, Timestamp: lines[0].Timestamp}}, lines...)
	}
	parts := make([]string, len(lines))
	for i, l := range lines {
		parts[i] = l.line()
	}
	item := pyjson.NewOrderedMap()
	item.Set("content", strings.Join(parts, "\n"))
	saveContext := defaultSaveContext
	if settings.Context != nil && *settings.Context != "" {
		saveContext = *settings.Context
	}
	item.Set("context", saveContext)
	item.Set("document_id", documentID)
	item.Set("event_date", lines[0].Timestamp)
	item.Set("update_mode", "append")
	meta := pyjson.NewOrderedMap()
	for k, v := range metadata.All() {
		meta.Set(k, pyStrValue(v))
	}
	meta.Set("session_id", sessionID)
	item.Set("metadata", meta)
	if settings.Tags != nil && len(*settings.Tags) > 0 {
		item.Set("tags", stringsAny(*settings.Tags))
	}
	if settings.ObservationScopes != nil {
		item.Set("observation_scopes", settings.ObservationScopes)
	}
	if s.retain == nil {
		return errors.New("sessions: retain is not available")
	}
	_, err := s.retain.SubmitAsyncRetain(ctx, entry.AsyncRequest{BankID: bankID, Items: []pipeline.Item{item}, RC: rc,
		Strategy: settings.Strategy, OperationID: plan.OperationID})
	return err
}

// pyStrValue is str(v) of a decoded JSON value.
func pyStrValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	r, _ := pyfmt.Repr(v)
	return r
}

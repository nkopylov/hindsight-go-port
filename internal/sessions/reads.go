package sessions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

const summaryColumns = "session_id, document_id, settings, metadata, watch_state->'pending' AS pending, message_count, " +
	"outcomes, thought_count, verdicts, last_seq, saved_seq, acked_thought, checking_since, created_at, last_event_at"

type summaryRow struct {
	sessionID, documentID       string
	settings, metadata, pending []byte
	outcomes, verdicts          []byte
	messageCount, thoughtCount  int64
	lastSeq, savedSeq, acked    int64
	checkingSince               *time.Time
	createdAt                   time.Time
	lastEventAt                 *time.Time
}

func (r *summaryRow) dest() []any {
	return []any{&r.sessionID, &r.documentID, &r.settings, &r.metadata, &r.pending, &r.messageCount, &r.outcomes,
		&r.thoughtCount, &r.verdicts, &r.lastSeq, &r.savedSeq, &r.acked, &r.checkingSince, &r.createdAt, &r.lastEventAt}
}

func intMap(m *pyjson.OrderedMap) apiresp.Map[int] {
	var out apiresp.Map[int]
	for k, v := range m.All() {
		out.Set(k, intOf(v))
	}
	return out
}

func anyMap(m *pyjson.OrderedMap) apiresp.Object {
	var out apiresp.Object
	for k, v := range m.All() {
		out.Set(k, apiresp.Any{V: v})
	}
	return out
}

func checked(outcomes *pyjson.OrderedMap) int {
	n := 0
	for k, v := range outcomes.All() {
		if !strings.HasPrefix(k, "skipped") && !strings.HasPrefix(k, "not checked") {
			n += intOf(v)
		}
	}
	return n
}

func (s *Service) summary(r *summaryRow) apiresp.SessionSummary {
	settings := ParseSettings(parseJSON(r.settings), DefaultSettings())
	out := apiresp.SessionSummary{SessionID: r.sessionID, DocumentID: r.documentID, Settings: settings.Response(),
		MessageCount: int(r.messageCount), CheckedCount: checked(counts(r.outcomes)), ThoughtCount: int(r.thoughtCount),
		Verdicts: intMap(counts(r.verdicts)), TurnCount: int(r.lastSeq), SavedTurnCount: int(r.savedSeq),
		UnsavedTurnCount: int(r.lastSeq - r.savedSeq), AckedThought: int(r.acked),
		Checking:  settings.Thoughts && s.checking(parseJSON(r.pending) != nil, r.checkingSince),
		CreatedAt: pydTime(r.createdAt), Metadata: anyMap(objOf(r.metadata))}
	if r.lastEventAt != nil {
		t := pydTime(*r.lastEventAt)
		out.LastEventAt = &t
	}
	return out
}

// Get is get: one session with its thoughts and latest moments.
func (s *Service) Get(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string) (*apiresp.SessionDetail, error) {
	ctx, err := s.e.BankWide(ctx, rc, "use sessions", bankID, plugin.GetSession)
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	var r summaryRow
	var goal *string
	var files []byte
	var turnsSinceSave int64
	var lastTurnEnd, lastID *string
	err = c.QueryRow(ctx, `SELECT `+summaryColumns+`, watch_state->>'goal' AS goal, watch_state->'files' AS files,
               turns_since_save, last_turn_end,
               (SELECT t.message_id FROM `+s.table(ctx, "session_turns")+` t
                WHERE t.bank_id = $1 AND t.session_id = $2 AND t.seq = s.last_seq) AS last_id
        FROM `+s.table(ctx, "sessions")+` s WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID).Scan(
		append(r.dest(), &goal, &files, &turnsSinceSave, &lastTurnEnd, &lastID)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	notes, err := s.thoughts(ctx, c.Conn, bankID, sessionID, 0, false)
	if err != nil {
		return nil, err
	}
	moments, err := s.recentMoments(ctx, c.Conn, bankID, sessionID)
	if err != nil {
		return nil, err
	}
	sum := s.summary(&r)
	d := &apiresp.SessionDetail{SessionID: sum.SessionID, DocumentID: sum.DocumentID, Settings: sum.Settings,
		MessageCount: sum.MessageCount, CheckedCount: sum.CheckedCount, ThoughtCount: sum.ThoughtCount, Verdicts: sum.Verdicts,
		TurnCount: sum.TurnCount, SavedTurnCount: sum.SavedTurnCount, UnsavedTurnCount: sum.UnsavedTurnCount,
		AckedThought: sum.AckedThought, Checking: sum.Checking, CreatedAt: sum.CreatedAt, LastEventAt: sum.LastEventAt,
		Metadata: sum.Metadata, Outcomes: intMap(counts(r.outcomes)), TurnsSinceSave: int(turnsSinceSave),
		SaveEveryTurns: s.e.Config.Static.SessionSaveEveryTurns, Files: []apiresp.FileChange{},
		Thoughts: []apiresp.ThoughtLog{}, RecentMoments: []apiresp.MomentRecord{},
		TurnOpen: lastID != nil && !sameStr(lastID, lastTurnEnd)}
	if goal != nil {
		d.Request = *goal
	}
	if l, ok := parseJSON(files).([]any); ok {
		for _, f := range l {
			fc := fileOf(f)
			d.Files = append(d.Files, apiresp.FileChange{Path: fc.Path, Added: fc.Added, Removed: fc.Removed})
		}
	}
	for _, n := range notes {
		d.Thoughts = append(d.Thoughts, *n)
	}
	d.RecentMoments = append(d.RecentMoments, moments...)
	return d, nil
}

func (s *Service) require(ctx context.Context, bankID, sessionID string) error {
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	var one int
	err = c.QueryRow(ctx, `SELECT 1 FROM `+s.table(ctx, "sessions")+` WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSessionNotFound
	}
	return err
}

// ReadTurns is read_turns: the session's turns in seq order, and whether more follow.
func (s *Service) ReadTurns(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string, fromSeq int64, toSeq *int64, limit int64) ([]*Turn, bool, error) {
	ctx, err := s.e.BankWide(ctx, rc, "use sessions", bankID, plugin.GetSession)
	if err != nil {
		return nil, false, err
	}
	if err := s.require(ctx, bankID, sessionID); err != nil {
		return nil, false, err
	}
	turns, err := s.readTurns(ctx, bankID, sessionID, fromSeq, toSeq, limit+1)
	if err != nil {
		return nil, false, err
	}
	more := int64(len(turns)) > limit
	if more {
		turns = turns[:limit]
	}
	return turns, more, nil
}

// Search is search: the bank's session turns matching the query, best first.
func (s *Service) Search(ctx context.Context, rc *engine.RequestContext, bankID string, q TurnSearch) ([]SearchHit, bool, error) {
	ctx, err := s.e.BankWide(ctx, rc, "use sessions", bankID, plugin.SearchSessions)
	if err != nil {
		return nil, false, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, false, err
	}
	hits, more, err := s.searchTurns(ctx, bankID, q)
	if err != nil {
		return nil, false, err
	}
	s.e.Tell(ctx, "session_search", func(v plugin.OperationValidator) error {
		return v.OnSessionSearchComplete(ctx, &plugin.SessionSearch{By: engine.Actor(ctx, rc), Bank: bankID, Query: q.Query, Results: len(hits)})
	})
	return hits, more, nil
}

func (s *Service) summaryOf(ctx context.Context, c *tx.Conn, bankID, sessionID string) (apiresp.SessionSummary, error) {
	var r summaryRow
	err := c.QueryRow(ctx, `SELECT `+summaryColumns+` FROM `+s.table(ctx, "sessions")+
		` WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID).Scan(r.dest()...)
	return s.summary(&r), err
}

// Update is update: the session's settings with the PATCH's non-null fields merged over them.
func (s *Service) Update(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string, fields *pyjson.OrderedMap) (*apiresp.SessionSummary, error) {
	ctx, err := s.e.BankWide(ctx, rc, "use sessions", bankID, plugin.UpdateSession)
	if err != nil {
		return nil, err
	}
	var settings Settings
	err = s.e.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		sessions := s.table(ctx, "sessions")
		var raw []byte
		err := c.QueryRow(ctx, `SELECT settings FROM `+sessions+` WHERE bank_id = $1 AND session_id = $2 FOR UPDATE`, bankID, sessionID).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSessionNotFound
		}
		if err != nil {
			return err
		}
		settings = ParseSettings(parseJSON(raw), DefaultSettings()).Merge(fields)
		_, err = c.Exec(ctx, `UPDATE `+sessions+` SET settings = $3::jsonb, updated_at = now() WHERE bank_id = $1 AND session_id = $2`,
			bankID, sessionID, settings.JSON())
		return err
	})
	if err != nil {
		return nil, err
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	sum, err := s.summaryOf(ctx, c.Conn, bankID, sessionID)
	c.Release()
	if err != nil {
		return nil, err
	}
	if settings.Document && sum.UnsavedTurnCount != 0 {
		s.queueSync(ctx, bankID, sessionID, false)
	}
	return &sum, nil
}

// ListQuery is list's filters.
type ListQuery struct {
	Limit, Offset int64
	Q             *string
	Start, End    *time.Time
}

// List is list: the bank's sessions, most recently updated first.
func (s *Service) List(ctx context.Context, rc *engine.RequestContext, bankID string, q ListQuery) (*apiresp.SessionListResponse, error) {
	ctx, err := s.e.BankWide(ctx, rc, "use sessions", bankID, plugin.ListSessions)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	sessions := s.table(ctx, "sessions")
	where := "bank_id = $1"
	args := []any{bankID}
	if q.Q != nil && *q.Q != "" {
		literal := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(pyfmt.Lower(*q.Q))
		args = append(args, "%"+literal+"%")
		where += fmt.Sprintf(" AND (LOWER(session_id) LIKE $%d ESCAPE '!'", len(args))
		if m := fullMatch(noteSearchRE, pyfmt.Strip(*q.Q)); m != nil {
			g, _ := m.Group(1)
			if n, err := strconv.ParseInt(g, 10, 64); err == nil {
				args = append(args, n)
				where += fmt.Sprintf(" OR EXISTS (SELECT 1 FROM %s c WHERE c.bank_id = $1 AND c.session_id = %s.session_id AND c.thought_number = $%d)",
					s.table(ctx, "session_moments"), sessions, len(args))
			}
		}
		where += ")"
	}
	if q.Start != nil {
		args = append(args, *q.Start)
		where += fmt.Sprintf(" AND updated_at >= $%d", len(args))
	}
	if q.End != nil {
		args = append(args, *q.End)
		where += fmt.Sprintf(" AND updated_at < $%d", len(args))
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	cols := make([]string, len(Verdicts))
	for i, v := range Verdicts {
		cols[i] = fmt.Sprintf("COALESCE(SUM((verdicts->>'%s')::int), 0) AS %s", v, v)
	}
	var total, thoughts int64
	vals := make([]int64, len(Verdicts))
	dest := []any{&total, &thoughts}
	for i := range vals {
		dest = append(dest, &vals[i])
	}
	if err := c.QueryRow(ctx, "SELECT COUNT(*) AS n, COALESCE(SUM(thought_count), 0) AS thoughts, "+strings.Join(cols, ", ")+
		" FROM "+sessions+" WHERE "+where, args...).Scan(dest...); err != nil {
		return nil, err
	}
	out := &apiresp.SessionListResponse{Items: []apiresp.SessionSummary{}, Total: int(total), Limit: int(q.Limit), Offset: int(q.Offset),
		Totals: apiresp.SessionTotals{ThoughtCount: int(thoughts)}}
	for i, v := range Verdicts {
		if vals[i] != 0 {
			out.Totals.Verdicts.Set(v, int(vals[i]))
		}
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE %s ORDER BY updated_at DESC LIMIT $%d OFFSET $%d`,
		summaryColumns, sessions, where, len(args)+1, len(args)+2), append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r summaryRow
		if err := rows.Scan(r.dest()...); err != nil {
			return nil, err
		}
		out.Items = append(out.Items, s.summary(&r))
	}
	return out, rows.Err()
}

// Delete is delete: the session, its moments and its turns, in one transaction.
func (s *Service) Delete(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string) error {
	ctx, err := s.e.BankWide(ctx, rc, "use sessions", bankID, plugin.DeleteSession)
	if err != nil {
		return err
	}
	var n int64
	err = s.e.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		tag, err := c.Exec(ctx, `DELETE FROM `+s.table(ctx, "sessions")+` WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		for _, t := range []string{"session_moments", "session_turns"} {
			if _, err := c.Exec(ctx, `DELETE FROM `+s.table(ctx, t)+` WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrSessionNotFound
	}
	return nil
}

// HitResponse is the hit as the API returns it.
func (h *SearchHit) Response() apiresp.SessionSearchHit {
	return apiresp.SessionSearchHit{SessionID: h.SessionID, Seq: int(h.Seq), Role: h.Role, At: pydTime(h.At),
		Snippet: h.Snippet, Score: apiresp.Float(h.Score)}
}

func fullMatch(re *pyre.Regexp, s string) *pyre.Match {
	if m := re.Search(s, 0); m != nil && m.Start == 0 && m.End == pyfmt.Len(s) {
		return m
	}
	return nil
}

// ActivityQuery selects what Activity counts; "" and nil are no filter.
type ActivityQuery struct {
	SessionID     *string
	Role          string
	Start, End    *time.Time
	BucketMinutes int
}

// Activity is activity: turns, and thoughts by verdict, counted per time bucket.
func (s *Service) Activity(ctx context.Context, rc *engine.RequestContext, bankID string, q ActivityQuery) (*apiresp.SessionActivity, error) {
	ctx, err := s.e.BankWide(ctx, rc, "use sessions", bankID, plugin.ListSessions)
	if err != nil {
		return nil, err
	}
	if err := s.banks.RequireBankExists(ctx, bankID); err != nil {
		return nil, err
	}
	if q.SessionID != nil {
		if err := s.require(ctx, bankID, *q.SessionID); err != nil {
			return nil, err
		}
	}
	size := int64(q.BucketMinutes) * 60
	at := func(bucket int64) apiresp.PydanticTime { return pydTime(time.Unix(bucket*size, 0).UTC()) }
	out := &apiresp.SessionActivity{BucketMinutes: q.BucketMinutes, Turns: []apiresp.TurnCount{}, Thoughts: []apiresp.ThoughtCount{}}
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()

	where, args := q.filter("at", []any{bankID}, false)
	rows, err := c.Query(ctx, fmt.Sprintf(`SELECT floor(extract(epoch from at) / %[1]d)::bigint AS bucket, thought->'feedback'->>'verdict' AS verdict, COUNT(*) AS n
        FROM %[2]s WHERE bank_id = $1 AND thought_seq IS NOT NULL%[3]s GROUP BY 1, 2 ORDER BY 1`,
		size, s.table(ctx, "session_moments"), where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var bucket, n int64
		var verdict *string
		if err := rows.Scan(&bucket, &verdict, &n); err != nil {
			return nil, err
		}
		if verdict != nil && !slices.Contains(Verdicts, *verdict) {
			verdict = nil
		}
		out.Thoughts = append(out.Thoughts, apiresp.ThoughtCount{At: at(bucket), Verdict: verdict, Count: int(n)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	where, args = q.filter("created_at", []any{bankID}, true)
	rows, err = c.Query(ctx, fmt.Sprintf(`SELECT floor(extract(epoch from created_at) / %[1]d)::bigint AS bucket, COUNT(*) AS n
        FROM %[2]s WHERE bank_id = $1 AND role <> '%[3]s'%[4]s GROUP BY 1 ORDER BY 1`,
		size, s.table(ctx, "session_turns"), droppedRole, where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var bucket, n int64
		if err := rows.Scan(&bucket, &n); err != nil {
			return nil, err
		}
		out.Turns = append(out.Turns, apiresp.TurnCount{At: at(bucket), Count: int(n)})
	}
	return out, rows.Err()
}

func (q *ActivityQuery) filter(timeColumn string, args []any, role bool) (string, []any) {
	where := ""
	add := func(column, op string, value any) {
		args = append(args, value)
		where += fmt.Sprintf(" AND %s %s $%d", column, op, len(args))
	}
	if q.SessionID != nil {
		add("session_id", "=", *q.SessionID)
	}
	if role && q.Role != "" {
		add("role", "=", q.Role)
	}
	if q.Start != nil {
		add(timeColumn, ">=", *q.Start)
	}
	if q.End != nil {
		add(timeColumn, "<", *q.End)
	}
	return where, args
}

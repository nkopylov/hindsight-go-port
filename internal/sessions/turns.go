package sessions

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// The turn store (engine/sessions/turns.py, PostgresTurnStore with the native text search).
const (
	droppedRole     = "dropped"
	snippetWords    = 32
	rankPool        = 2000
	turnTextCap     = 8192
	turnTextKeep    = 4096
	dfCap           = 50_000
	keywordIDFShare = "0.5"
	keywordIDFFloor = "2.0"
)

// IndexedText is session_turns_indexed_text: a long turn's first and last 4096 characters.
func IndexedText(text string) string {
	if len(text) <= turnTextCap {
		return text
	}
	n := pyfmt.Len(text)
	return pyfmt.Slice(text, 0, turnTextKeep) + " " + pyfmt.Slice(text, n-turnTextKeep, n)
}

// storedData is stored_turn's data: the turn without seq, at, role and content, defaults left out.
func storedData(t *Turn, indexToolOutput bool) (*string, string) {
	data := pyjson.NewOrderedMap()
	data.Set("id", t.ID)
	switch t.Role {
	case "assistant":
		if len(t.ToolCalls) > 0 {
			calls := make([]any, len(t.ToolCalls))
			for i, c := range t.ToolCalls {
				calls[i] = toolCallMap(c, true)
			}
			data.Set("tool_calls", calls)
		}
		if t.ModelCall != nil {
			mc := pyjson.NewOrderedMap()
			for _, k := range modelCallFields {
				v := get(t.ModelCall, k)
				if v == nil || (k != "id" && k != "model" && intOf(v) == 0) {
					continue
				}
				mc.Set(k, v)
			}
			data.Set("model_call", mc)
		}
	case "tool":
		if t.ToolCallID != "" {
			data.Set("tool_call_id", t.ToolCallID)
		}
		if t.IsError {
			data.Set("is_error", true)
		}
	}
	text := &t.Content
	if t.Role == "tool" && !indexToolOutput {
		data.Set("content", t.Content)
		text = nil
	}
	s, err := pyjson.Dumps(data, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return text, s
}

func turnFromStored(seq int64, role string, at time.Time, text *string, raw []byte) (*Turn, error) {
	data := pyjson.NewOrderedMap()
	if len(raw) > 0 {
		v, err := pyjson.Loads(raw)
		if err != nil {
			return nil, err
		}
		if m, ok := v.(*pyjson.OrderedMap); ok {
			data = m
		}
	}
	t := &Turn{Seq: seq, Role: role, At: at}
	t.ID, _ = get(data, "id").(string)
	if text != nil {
		t.Content = *text
	} else {
		t.Content, _ = get(data, "content").(string)
	}
	if l, ok := get(data, "tool_calls").([]any); ok {
		for _, c := range l {
			t.ToolCalls = append(t.ToolCalls, toolCallOf(c))
		}
	}
	if mc, ok := get(data, "model_call").(*pyjson.OrderedMap); ok {
		t.ModelCall = mc
	}
	t.ToolCallID, _ = get(data, "tool_call_id").(string)
	t.IsError, _ = get(data, "is_error").(bool)
	return t, nil
}

func toolCallOf(v any) ToolCall {
	m, _ := v.(*pyjson.OrderedMap)
	c := ToolCall{Type: "function"}
	c.ID, _ = get(m, "id").(string)
	if s, ok := get(m, "type").(string); ok {
		c.Type = s
	}
	fn, _ := get(m, "function").(*pyjson.OrderedMap)
	c.Name, _ = get(fn, "name").(string)
	c.Arguments = get(fn, "arguments")
	return c
}

func (s *Service) table(ctx context.Context, name string) string { return s.e.Names.Table(ctx, name) }

func (s *Service) appendTurns(ctx context.Context, c *tx.Conn, bankID, sessionID string, turns []*Turn, indexToolOutput bool) error {
	for _, t := range turns {
		text, data := storedData(t, indexToolOutput)
		indexed := ""
		if text != nil {
			indexed = IndexedText(*text)
		}
		if _, err := c.Exec(ctx, `INSERT INTO `+s.table(ctx, "session_turns")+`
            (bank_id, session_id, seq, role, created_at, text, data, message_id, search_vector)
            VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, to_tsvector('simple', $9::text))`,
			bankID, sessionID, t.Seq, t.Role, t.At, text, data, t.ID, indexed); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) messageIDAt(ctx context.Context, c *tx.Conn, bankID, sessionID string, seq int64) (*string, error) {
	var id *string
	err := c.QueryRow(ctx, `SELECT message_id FROM `+s.table(ctx, "session_turns")+
		` WHERE bank_id = $1 AND session_id = $2 AND seq = $3`, bankID, sessionID, seq).Scan(&id)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return id, err
}

func (s *Service) storedIDs(ctx context.Context, c *tx.Conn, bankID, sessionID string, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := c.Query(ctx, `SELECT message_id FROM `+s.table(ctx, "session_turns")+
		` WHERE bank_id = $1 AND session_id = $2 AND message_id = ANY($3::text[])`, bankID, sessionID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func (s *Service) readTurns(ctx context.Context, bankID, sessionID string, fromSeq int64, toSeq *int64, limit int64) ([]*Turn, error) {
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	args := []any{bankID, sessionID, fromSeq}
	upper := ""
	if toSeq != nil {
		args = append(args, *toSeq)
		upper = fmt.Sprintf(" AND seq <= $%d", len(args))
	}
	args = append(args, limit)
	rows, err := c.Query(ctx, fmt.Sprintf(`SELECT seq, role, created_at, text, data FROM %s
        WHERE bank_id = $1 AND session_id = $2 AND seq >= $3%s AND role <> '%s'
        ORDER BY seq LIMIT $%d`, s.table(ctx, "session_turns"), upper, droppedRole, len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Turn
	for rows.Next() {
		var seq int64
		var role string
		var at time.Time
		var text *string
		var data []byte
		if err := rows.Scan(&seq, &role, &at, &text, &data); err != nil {
			return nil, err
		}
		t, err := turnFromStored(seq, role, at, text, data)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TurnSearch is a search of the bank's session turns.
type TurnSearch struct {
	Query      string
	Limit      int64
	SessionIDs []string
	Start, End *time.Time
	Role       *string
}

// SearchHit is SessionSearchHit.
type SearchHit struct {
	SessionID string
	Seq       int64
	Role      string
	At        time.Time
	Snippet   string
	Score     float64
}

func idfTermCTEs(table, bankParam, queryParam, nSQL string) []string {
	return []string{
		"n AS (SELECT (" + nSQL + ") AS n)",
		fmt.Sprintf(`df AS (
            SELECT w.w, df.df
            FROM (SELECT DISTINCT unnest(tsvector_to_array(to_tsvector('simple', %s)))) AS w(w),
              LATERAL (SELECT count(*)::float8 AS df FROM (
                       SELECT 1 FROM %s x
                       WHERE x.bank_id = %s AND x.search_vector @@ to_tsquery('simple', quote_literal(w.w))
                       LIMIT %d) m) df
            WHERE df.df > 0)`, queryParam, table, bankParam, dfCap),
		"idf AS (SELECT df.w, ln(1 + greatest(n.n - df.df, 0) / (df.df + 0.5) + 0.5 / (df.df + 0.5)) AS idf FROM df, n)",
		"terms AS (SELECT w, idf FROM idf WHERE idf >= least(" + keywordIDFShare + " * (SELECT max(idf) FROM idf), " +
			keywordIDFFloor + "))",
		"tq AS (SELECT to_tsquery('simple', string_agg(quote_literal(w), ' | ')) AS q FROM terms)",
	}
}

func (s *Service) searchTurns(ctx context.Context, bankID string, q TurnSearch) ([]SearchHit, bool, error) {
	tokens := pyre.TokenizeQuery(q.Query)
	if len(tokens) == 0 {
		return nil, false, nil
	}
	turns := s.table(ctx, "session_turns")
	args := []any{bankID, q.Query}
	ctes := idfTermCTEs(turns, "$1", "$2",
		"SELECT coalesce(sum(last_seq), 0)::float8 FROM "+s.table(ctx, "sessions")+" WHERE bank_id = $1")
	orderBy := "(SELECT coalesce(sum(w.idf), 0) FROM terms w " +
		"WHERE t.search_vector @@ to_tsquery('simple', quote_literal(w.w))) DESC, " +
		"ts_rank_cd(t.search_vector, (SELECT q FROM tq)) DESC, t.created_at DESC, t.session_id, t.seq DESC"
	where := ""
	if len(q.SessionIDs) > 0 {
		args = append(args, q.SessionIDs)
		where += fmt.Sprintf(" AND t.session_id = ANY($%d::text[])", len(args))
	}
	if q.Start != nil {
		args = append(args, *q.Start)
		where += fmt.Sprintf(" AND t.created_at >= $%d", len(args))
	}
	if q.End != nil {
		args = append(args, *q.End)
		where += fmt.Sprintf(" AND t.created_at < $%d", len(args))
	}
	if q.Role != nil {
		args = append(args, *q.Role)
		where += fmt.Sprintf(" AND t.role = $%d", len(args))
	}
	args = append(args, q.Limit+1)
	source := fmt.Sprintf("%s t WHERE t.bank_id = $1%s AND t.search_vector @@ (SELECT q FROM tq)", turns, where)
	ctes = append(ctes, fmt.Sprintf(`pool AS (
                        SELECT t.session_id, t.seq FROM %s
                        ORDER BY t.created_at DESC LIMIT %d)`, source, rankPool))
	source = "pool p JOIN " + turns + " t ON t.bank_id = $1 AND t.session_id = p.session_id AND t.seq = p.seq"
	ctes = append(ctes, fmt.Sprintf(`page AS (
                    SELECT t.session_id, t.seq, ROW_NUMBER() OVER (ORDER BY %s) AS rnk
                    FROM %s
                    ORDER BY %s
                    LIMIT $%d)`, orderBy, source, orderBy, len(args)))
	c, err := s.acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	defer c.Release()
	rows, err := c.Query(ctx, "WITH "+strings.Join(ctes, ", ")+`
                SELECT t.session_id, t.seq, t.role, t.created_at, t.text AS snippet, 1.0 / (60 + p.rnk) AS score
                FROM page p
                JOIN `+turns+` t ON t.bank_id = $1 AND t.session_id = p.session_id AND t.seq = p.seq
                ORDER BY p.rnk`, args...)
	if err != nil {
		return nil, false, err
	}
	var hits []SearchHit
	var texts []string
	for rows.Next() {
		var h SearchHit
		var text *string
		var score float64
		if err := rows.Scan(&h.SessionID, &h.Seq, &h.Role, &h.At, &text, &score); err != nil {
			rows.Close()
			return nil, false, err
		}
		h.Score = math.Round(score*1e6) / 1e6
		hits = append(hits, h)
		if text == nil {
			texts = append(texts, "")
		} else {
			texts = append(texts, IndexedText(*text))
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(hits) > 0 {
		heads, err := c.Query(ctx, "SELECT ts_headline('simple', u.x, to_tsquery('simple', $1), "+
			fmt.Sprintf(`'MaxWords=%d, MinWords=%d, StartSel="", StopSel=""') AS h `, snippetWords, snippetWords/2)+
			"FROM unnest($2::text[]) WITH ORDINALITY AS u(x, i) ORDER BY u.i", strings.Join(tokens, " | "), texts)
		if err != nil {
			return nil, false, err
		}
		i := 0
		for heads.Next() {
			var h *string
			if err := heads.Scan(&h); err != nil {
				heads.Close()
				return nil, false, err
			}
			if h != nil {
				hits[i].Snippet = pyfmt.Strip(*h)
			}
			i++
		}
		heads.Close()
		if err := heads.Err(); err != nil {
			return nil, false, err
		}
	}
	more := int64(len(hits)) > q.Limit
	if more {
		hits = hits[:q.Limit]
	}
	return hits, more, nil
}

func (s *Service) dropUpTo(ctx context.Context, bankID, sessionID string, seq int64, idsKept int64) error {
	return s.e.Pool.RetryTx(ctx, func(ctx context.Context, c *tx.Conn) error {
		turns := s.table(ctx, "session_turns")
		if _, err := c.Exec(ctx, `DELETE FROM `+turns+` WHERE bank_id = $1 AND session_id = $2 AND seq <= $3`,
			bankID, sessionID, seq-idsKept); err != nil {
			return err
		}
		_, err := c.Exec(ctx, `UPDATE `+turns+` SET role = '`+droppedRole+`', text = NULL, data = '{}', search_vector = NULL`+
			` WHERE bank_id = $1 AND session_id = $2 AND seq <= $3 AND role <> '`+droppedRole+`'`, bankID, sessionID, seq)
		return err
	})
}

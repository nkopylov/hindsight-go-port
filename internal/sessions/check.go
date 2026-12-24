package sessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
)

// The memory check's limits (engine/sessions/service.py).
const (
	reflectMaxTokens = 600
	checkMaxLLMCalls = 3
	minQuoteScore    = 3
)

// checkTimeout is CHECK_TIMEOUT_S; a var so tests can shorten it.
var checkTimeout = 120 * time.Second

// Reflector runs the check's reflect.
type Reflector func(ctx context.Context, req reflect.Request) (*reflect.ReflectResult, error)

// UnitReader is get_memory_unit: the detail view of a memory, nil when the bank has none.
type UnitReader func(ctx context.Context, rc *engine.RequestContext, bankID, memoryID string) (*pyjson.OrderedMap, error)

// ChunkReader is get_chunk's chunk_text; ok false when there is no such chunk.
type ChunkReader func(ctx context.Context, rc *engine.RequestContext, chunkID string) (text string, ok bool, err error)

type sourcePick struct {
	source apiresp.SessionThoughtSource
	score  *float64
}

func setOf(l []string) map[string]bool {
	m := make(map[string]bool, len(l))
	for _, s := range l {
		m[s] = true
	}
	return m
}

func overlaps(a, b []string) bool {
	in := setOf(b)
	for _, s := range a {
		if in[s] {
			return true
		}
	}
	return false
}

// traceSteps is _trace_steps: reflect's searches and model calls, in the order they started.
func traceSteps(r *reflect.ReflectResult) []apiresp.TraceStep {
	type step struct {
		at  int64
		seq int
		s   apiresp.TraceStep
	}
	var steps []step
	for _, t := range r.ToolTrace {
		found := 0
		if t.Output != nil {
			for _, k := range t.Output.Keys() {
				if l, ok := get(t.Output, k).([]any); ok {
					found += len(l)
				}
			}
		}
		query := ""
		if q, ok := get(t.Input, "query").(string); ok {
			query = pyfmt.Slice(q, 0, 200)
		}
		steps = append(steps, step{t.StartedAtMS, t.Seq, apiresp.TraceStep{Kind: t.Tool, Ms: int(t.DurationMS), Detail: fmt.Sprintf("%s -> %d found", query, found)}})
	}
	for _, c := range r.LLMTrace {
		t := apiresp.TraceStep{Kind: c.Scope, Ms: int(c.DurationMS)}
		if !strings.HasPrefix(c.Scope, "decision") && !strings.HasSuffix(c.Scope, "_err") {
			in, out := int(c.InputTokens), int(c.OutputTokens)
			t.InputTokens, t.OutputTokens = &in, &out
		}
		steps = append(steps, step{c.StartedAtMS, c.Seq, t})
	}
	slices.SortStableFunc(steps, func(a, b step) int { return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.seq, b.seq)) })
	out := make([]apiresp.TraceStep, len(steps))
	for i, s := range steps {
		out[i] = s.s
	}
	return out
}

func (s *Service) recentThoughts(ctx context.Context, c *tx.Conn, bankID, sessionID string, since time.Time) ([]*apiresp.ThoughtLog, error) {
	rows, err := c.Query(ctx, `SELECT thought FROM `+s.table(ctx, "session_moments")+`
        WHERE bank_id = $1 AND session_id = $2 AND thought_seq IS NOT NULL AND at >= $3 ORDER BY thought_seq`, bankID, sessionID, since)
	if err != nil {
		return nil, err
	}
	return scanThoughts(rows)
}

func texts(notes []*apiresp.ThoughtLog) []string {
	out := make([]string, len(notes))
	for i, n := range notes {
		out[i] = n.Text
	}
	return out
}

func isoTime(v any) *apiresp.PydanticTime {
	s, ok := v.(string)
	if !ok || s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	return &apiresp.PydanticTime{Time: t}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func ptrStr(s string) *string { return &s }

// check is _check: one reflect for the moment, filtered, then recorded (a thought when it goes out).
func (s *Service) check(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string, m *Moment, state *WatchState) error {
	goal := state.Goal
	if goal == "" {
		goal = m.Text
	}
	var asideNotes, spentNotes, recentNotes []*apiresp.ThoughtLog
	err := s.withConn(ctx, func(c *tx.Conn) error {
		var err error
		if asideNotes, err = s.thoughtsNumbered(ctx, c, bankID, sessionID, state.SetAside); err != nil {
			return err
		}
		for _, n := range asideNotes {
			if n.Feedback != nil && (n.Feedback.Verdict == "outdated" || n.Feedback.Verdict == "all_clear") {
				spentNotes = append(spentNotes, n)
			}
		}
		recentNotes, err = s.recentThoughts(ctx, c, bankID, sessionID, s.now().Add(-RecentRewordS*time.Second))
		return err
	})
	if err != nil {
		return err
	}
	aside := texts(asideNotes)
	sitText := Situation(goal, m, state.Sent, aside, state.RequestFile, state.EarlierGoals)
	asked := QuestionFor(state)
	text, failure := "", ""
	var memories []apiresp.TraceMemory
	var steps []apiresp.TraceStep
	startedAt := s.now()
	t0 := clock.Monotonic{}.Now()
	operation := "reflect"
	run := llm.NewTraceContext(&bankID, &operation, nil)
	result, err := s.reflectCheck(llm.WithTraceContext(ctx, run), rc, bankID, asked, sitText)
	var te *reflect.TimeoutError
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &te):
		slog.WarnContext(ctx, fmt.Sprintf("session check timed out for %s/%s after %ds", bankID, sessionID, int(checkTimeout.Seconds())))
		failure = "timeout"
	case err != nil:
		slog.WarnContext(ctx, fmt.Sprintf("session check failed for %s/%s: %v", bankID, sessionID, err))
		failure = "failed"
	default:
		text = StripRefs(result.Text)
		for _, f := range result.BasedOn.Memories() {
			memories = append(memories, apiresp.TraceMemory{ID: f.ID, Text: pyfmt.Slice(f.Text, 0, 500)})
		}
		steps = traceSteps(result)
	}
	reflectMs := int(clock.Since(t0).Milliseconds())
	memoryIDs := make([]string, len(memories))
	for i, x := range memories {
		memoryIDs[i] = x.ID
	}

	outcome := "silent"
	if failure != "" {
		outcome = "error"
	}
	var source *sourcePick
	repeat := ""
	if text != "" && failure == "" {
		switch {
		case SaysNoProblem(text) || RetellsInstructions(text):
			text = ""
		default:
			var spent []string
			for _, n := range spentNotes {
				if overlaps(n.MemoryIDs, memoryIDs) {
					spent = append(spent, n.Text)
				}
			}
			repeat = IsRepeat(state, text, memoryIDs, aside, texts(recentNotes), m.Trigger == "request" || strings.Contains(m.Text, " failed: "), spent)
			if repeat == "" && s.fromThisSession(ctx, rc, bankID, sessionID, memoryIDs) {
				repeat = "own_session"
			}
			if repeat != "" {
				outcome = "repeat"
			} else {
				source = s.sourceOf(ctx, rc, bankID, memoryIDs, text, sitText)
				outcome = "thought"
			}
		}
	}
	ctxCut := pyfmt.Slice(sitText, 0, 4000)
	if memories == nil {
		memories = []apiresp.TraceMemory{}
	}
	if steps == nil {
		steps = []apiresp.TraceStep{}
	}
	now := s.now()
	rec := momentRecord(now, parseIso(m.SeenAt, now), m.Trigger, m.Text, m.Seq, m.FromSeq, outcome)
	if m.SeenAt == "" {
		rec.SeenAt = nil
	}
	started := pydTime(startedAt)
	rec.StartedAt = &started
	if repeat != "" {
		rec.RepeatReason = ptrStr(repeat)
		rec.Thought = ptrStr(pyfmt.Slice(text, 0, 1000))
	}
	ms := int(clock.Since(t0).Milliseconds())
	rec.Ms = &ms
	if outcome != "thought" {
		rec.Trace = &apiresp.ThoughtTrace{Question: asked, Context: ctxCut, Steps: steps, Memories: memories, Answer: text, ReflectMs: reflectMs, TraceID: &run.TraceID}
	}

	return s.e.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		sessions := s.table(ctx, "sessions")
		var stateRaw []byte
		var thoughtCount int64
		err := c.QueryRow(ctx, `SELECT watch_state, thought_count FROM `+sessions+`
            WHERE bank_id = $1 AND session_id = $2 FOR UPDATE`, bankID, sessionID).Scan(&stateRaw, &thoughtCount)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		state := ParseWatchState(parseJSON(stateRaw))
		var notes []*apiresp.ThoughtLog
		if repeat == "same_words" || repeat == "same_memories" {
			if notes, err = s.thoughts(ctx, c, bankID, sessionID, 0, false); err != nil {
				return err
			}
		}
		rec.RepeatOf = repeatOf(repeat, text, memoryIDs, notes, asideNotes, recentNotes, spentNotes)
		number := 0
		var note *apiresp.ThoughtLog
		if outcome == "thought" {
			RecordNote(state, text, memoryIDs)
			if _, err := c.Exec(ctx, `SELECT bank_id FROM `+s.table(ctx, "banks")+` WHERE bank_id = $1 FOR UPDATE`, bankID); err != nil {
				return err
			}
			if err := c.QueryRow(ctx, `SELECT COALESCE(MAX(last_thought_number), 0) + 1 FROM `+sessions+` WHERE bank_id = $1`, bankID).Scan(&number); err != nil {
				return err
			}
			rec.ThoughtNumber = &number
			trace := &apiresp.ThoughtTrace{Question: asked, Context: ctxCut, Steps: steps, Memories: memories, Answer: text, ReflectMs: reflectMs, TraceID: &run.TraceID}
			var src *apiresp.SessionThoughtSource
			if source != nil {
				src = &source.source
				if source.score != nil {
					q := apiresp.Float(*source.score)
					trace.QuoteScore = &q
				}
			}
			note = &apiresp.ThoughtLog{Seq: int(thoughtCount) + 1, Number: number, Text: text, Trigger: m.Trigger, Moment: rec.Moment,
				TurnSeq: rec.TurnSeq, FromSeq: rec.FromSeq, MemoryIDs: memoryIDs, Source: src, Trace: trace, CreatedAt: pydTime(s.now())}
		}
		added := 0
		if number != 0 {
			added = 1
		}
		if _, err := c.Exec(ctx, `UPDATE `+sessions+`
            SET watch_state = $3::jsonb, checking_since = NULL,
                thought_count = thought_count + $4, last_thought_number = GREATEST(last_thought_number, $5),
                updated_at = now()
            WHERE bank_id = $1 AND session_id = $2`, bankID, sessionID, state.JSON(), added, number); err != nil {
			return err
		}
		return s.record(ctx, c, bankID, sessionID, []apiresp.MomentRecord{rec}, note)
	})
}

// repeatOf is the thought a held-back one repeated, so a reader can open it.
func repeatOf(repeat, text string, memoryIDs []string, notes, aside, recent, spent []*apiresp.ThoughtLog) *int {
	pick := func(n *apiresp.ThoughtLog) *int { v := n.Number; return &v }
	switch repeat {
	case "same_words":
		for _, n := range slices.Backward(notes) {
			if n.Text == pyfmt.Strip(text) {
				return pick(n)
			}
		}
	case "same_memories":
		for _, n := range slices.Backward(notes) {
			if overlaps(n.MemoryIDs, memoryIDs) {
				return pick(n)
			}
		}
	case "set_aside", "recent":
		pool := recent
		if repeat == "set_aside" {
			pool = aside
		}
		for _, n := range pool {
			if Rewords(text, []string{n.Text}, SameClaim) {
				return pick(n)
			}
		}
		for _, n := range spent {
			if Rewords(text, []string{n.Text}, SpentClaim) {
				return pick(n)
			}
		}
	}
	return nil
}

func (s *Service) reflectCheck(ctx context.Context, rc *engine.RequestContext, bankID, query, context_ string) (*reflect.ReflectResult, error) {
	if s.Reflect == nil {
		return nil, errors.New("reflect is not available")
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	calls := checkMaxLLMCalls
	return s.Reflect(ctx, reflect.Request{RC: rc, BankID: bankID, Query: query, Context: &context_, Budget: "low",
		MaxTokens: reflectMaxTokens, ExcludeMentalModels: true, Abstain: true, EvidenceTextOnly: true, MaxLLMCalls: &calls, SessionCheck: true})
}

func (s *Service) withConn(ctx context.Context, f func(c *tx.Conn) error) error {
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return f(c.Conn)
}

func (s *Service) unit(ctx context.Context, rc *engine.RequestContext, bankID, id string) (*pyjson.OrderedMap, error) {
	if s.Units == nil {
		return nil, errors.New("memory units are not available")
	}
	return s.Units(ctx, rc, bankID, id)
}

// fromThisSession is _from_this_session: whether the note rests on a memory built only from this
// session's own saved turns. Unknown is false: the note stands.
func (s *Service) fromThisSession(ctx context.Context, rc *engine.RequestContext, bankID, sessionID string, memoryIDs []string) bool {
	if len(memoryIDs) == 0 {
		return false
	}
	own, err := func() (string, error) {
		var own *string
		err := s.withConn(ctx, func(c *tx.Conn) error {
			err := c.QueryRow(ctx, `SELECT document_id FROM `+s.table(ctx, "sessions")+` WHERE bank_id = $1 AND session_id = $2`,
				bankID, sessionID).Scan(&own)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		})
		if own == nil {
			return "", err
		}
		return *own, err
	}()
	if err == nil && own != "" {
		for _, mid := range memoryIDs {
			var u *pyjson.OrderedMap
			if u, err = s.unit(ctx, rc, bankID, mid); err != nil {
				break
			}
			if u == nil {
				continue
			}
			sources := anyStrings(get(u, "source_memory_ids"))
			docs := map[any]bool{}
			if len(sources) == 0 {
				docs[get(u, "document_id")] = true
			}
			for _, sid := range sources {
				var src *pyjson.OrderedMap
				if src, err = s.unit(ctx, rc, bankID, sid); err != nil {
					break
				}
				docs[get(src, "document_id")] = true
			}
			if err != nil {
				break
			}
			if len(docs) == 1 && docs[own] {
				return true
			}
		}
	}
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("session own-source check failed for %s: %v", bankID, err))
	}
	return false
}

// sourceOf is _source_of: the sentence that backs the note best, verbatim, among the chunks the
// note's memories were extracted from; nil when there is none.
func (s *Service) sourceOf(ctx context.Context, rc *engine.RequestContext, bankID string, memoryIDs []string, note, seen string) *sourcePick {
	if len(memoryIDs) == 0 {
		return nil
	}
	p, err := s.pickSource(ctx, rc, bankID, memoryIDs, note, seen)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("session note source lookup failed for %s: %v", bankID, err))
		return nil
	}
	return p
}

func (s *Service) pickSource(ctx context.Context, rc *engine.RequestContext, bankID string, memoryIDs []string, note, seen string) (*sourcePick, error) {
	var used []*pyjson.OrderedMap
	for _, id := range memoryIDs {
		u, err := s.unit(ctx, rc, bankID, id)
		if err != nil {
			return nil, err
		}
		if u != nil {
			used = append(used, u)
		}
	}
	backing := func(u *pyjson.OrderedMap) (float64, bool) { return QuoteScore(str(get(u, "text")), note) }
	ranked := slices.Clone(used)
	slices.SortStableFunc(ranked, func(a, b *pyjson.OrderedMap) int {
		sa, oka := backing(a)
		sb, okb := backing(b)
		switch {
		case oka && okb:
			return cmp.Compare(sb, sa)
		case oka:
			return -1
		case okb:
			return 1
		}
		return 0
	})
	ranked = ranked[:min(3, len(ranked))]
	if len(ranked) == 0 {
		return nil, nil
	}
	var seenWords map[string]bool
	if seen != "" {
		seenWords = Words(seen)
	}
	var best *sourcePick
	var topUnits []*pyjson.OrderedMap
	for _, memory := range ranked {
		units := []*pyjson.OrderedMap{memory}
		sources := anyStrings(get(memory, "source_memory_ids"))
		for _, sid := range sources[:min(12, len(sources))] {
			u, err := s.unit(ctx, rc, bankID, sid)
			if err != nil {
				return nil, err
			}
			if u == nil || str(get(u, "chunk_id")) == "" {
				continue
			}
			if !slices.ContainsFunc(units, func(x *pyjson.OrderedMap) bool { return get(x, "chunk_id") == get(u, "chunk_id") }) {
				units = append(units, u)
			}
		}
		slices.SortStableFunc(units, func(a, b *pyjson.OrderedMap) int {
			return strings.Compare(str(get(b, "mentioned_at")), str(get(a, "mentioned_at")))
		})
		if topUnits == nil {
			topUnits = units
		}
		for _, u := range units {
			chunkID, docID := str(get(u, "chunk_id")), str(get(u, "document_id"))
			if chunkID == "" || docID == "" {
				continue
			}
			chunk := ""
			if s.Chunks != nil {
				t, _, err := s.Chunks(ctx, rc, chunkID)
				if err != nil {
					return nil, err
				}
				chunk = t
			}
			quote := BestSentence(Readable(chunk), note, seenWords)
			if quote == "" {
				continue
			}
			score, ok := QuoteScore(quote, note)
			if ok && (best == nil || best.score == nil || score > *best.score) {
				best = &sourcePick{source: apiresp.SessionThoughtSource{DocumentID: docID, Quote: quote, MentionedAt: isoTime(get(u, "mentioned_at"))}, score: &score}
			}
		}
		if best != nil && best.score != nil && *best.score >= minQuoteScore {
			break
		}
	}
	if best != nil {
		if best.score != nil && *best.score < minQuoteScore {
			best.source.Quote = ""
		}
		return best, nil
	}
	for _, u := range topUnits {
		if d := str(get(u, "document_id")); d != "" {
			return &sourcePick{source: apiresp.SessionThoughtSource{DocumentID: d, MentionedAt: isoTime(get(u, "mentioned_at"))}}, nil
		}
	}
	return nil, nil
}

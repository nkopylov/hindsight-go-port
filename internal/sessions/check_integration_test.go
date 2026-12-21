//go:build integration

package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
)

// The memory check, ported from test_sessions.py. The Python tests run the sync inside the append
// (a synchronous task backend); here each append is followed by RunSync.

type answer struct {
	text string
	ids  []string
}

type fixture struct {
	t     *testing.T
	ctx   context.Context
	e     *engine.Engine
	svc   *Service
	rc    *engine.RequestContext
	calls []reflect.Request
	trace []string // the trace id bound around each reflect call
}

var itURL string

// TestChecks runs every check test on one database.
func TestChecks(t *testing.T) {
	ctx := context.Background()
	itURL = dbtest.URL(t)
	if _, err := schema.Startup(ctx, itURL, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 3, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		f    func(*testing.T)
	}{
		{"CheckTimeoutIsCountedAsError", checkCheckTimeoutIsCountedAsError},
		{"WithoutThoughtsNoCheckRuns", checkWithoutThoughtsNoCheckRuns},
		{"ThoughtQueryIsAddedToEveryCheckUntilCleared", checkThoughtQueryIsAddedToEveryCheckUntilCleared},
		{"SecondRewordingOfRecentThoughtIsHeldBack", checkSecondRewordingOfRecentThoughtIsHeldBack},
		{"NoteIsDeliveredUntilAckedAndNeverRepeated", checkNoteIsDeliveredUntilAckedAndNeverRepeated},
		{"ClientThatLostItsAckIsNotHandedOldNotesAgain", checkClientThatLostItsAckIsNotHandedOldNotesAgain},
		{"EmptyAnswerIsCountedSilent", checkEmptyAnswerIsCountedSilent},
		{"FailedCheckIsCountedAndTheSessionGoesOn", checkFailedCheckIsCountedAndTheSessionGoesOn},
		{"NoteSentWordForWordIsARepeat", checkNoteSentWordForWordIsARepeat},
		{"NoteRestingOnThisSessionsOwnTurnsIsNotSent", checkNoteRestingOnThisSessionsOwnTurnsIsNotSent},
		{"NoteIsQuotedFromTheChunkThatStatesItsRule", checkNoteIsQuotedFromTheChunkThatStatesItsRule},
		{"NoteIsSourcedFromTheMemoryThatStatesIt", checkNoteIsSourcedFromTheMemoryThatStatesIt},
		{"WeakQuoteIsDroppedAndTheDocumentIsNamed", checkWeakQuoteIsDroppedAndTheDocumentIsNamed},
		{"SentenceTheAgentAlreadySeesIsNotTheQuote", checkSentenceTheAgentAlreadySeesIsNotTheQuote},
		{"SentNoteCarriesItsQuotedSource", checkSentNoteCarriesItsQuotedSource},
		{"WrongVerdictMutesTheNoteAndALaterCreditWins", checkWrongVerdictMutesTheNoteAndALaterCreditWins},
		{"NotesAreNumberedAcrossTheBankAndFoundByNumber", checkNotesAreNumberedAcrossTheBankAndFoundByNumber},
		{"NoteKeepsEveryStepAndEachCheckLeavesAShortRecord", checkNoteKeepsEveryStepAndEachCheckLeavesAShortRecord},
		{"NewSessionStillHearsWhatAnEarlierOneSetAside", checkNewSessionStillHearsWhatAnEarlierOneSetAside},
		{"ActivityTimesThePromptsAndThoughts", checkActivityTimesThePromptsAndThoughts},
		{"ThoughtsWorkWithoutADocument", checkThoughtsWorkWithoutADocument},
		{"MomentSetAsideBeforeAnyCheckIsKeptWithWhy", checkMomentSetAsideBeforeAnyCheckIsKeptWithWhy},
		{"ThoughtNumbersKeepCountingAfterOldRowsAreGone", checkThoughtNumbersKeepCountingAfterOldRowsAreGone},
	} {
		t.Run(c.name, c.f)
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	pl, err := pool.Open(ctx, pool.Options{URL: itURL, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Static.EnableSessions = true
	cfg.Static.SessionCheckQuietMs = 0
	cfg.Static.SessionCheckMaxWaitMs = 0
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clock.Real{})
	t.Cleanup(e.Close)
	f := &fixture{t: t, ctx: ctx, e: e, svc: New(e, banks.New(e), nil), rc: &engine.RequestContext{}}
	f.units(nil, nil)
	return f
}

func (f *fixture) answers(a ...answer) {
	f.svc.Reflect = func(ctx context.Context, req reflect.Request) (*reflect.ReflectResult, error) {
		f.calls = append(f.calls, req)
		id := ""
		if tc := llm.TraceContextFrom(ctx); tc != nil {
			id = tc.TraceID
		}
		f.trace = append(f.trace, id)
		next := answer{}
		if len(a) > 0 {
			next, a = a[0], a[1:]
		}
		r := &reflect.ReflectResult{Text: next.text, LLMTrace: []reflect.LLMCall{{Scope: "final", DurationMS: 5, InputTokens: 100, OutputTokens: 10}}}
		for _, id := range next.ids {
			r.BasedOn.Observation = append(r.BasedOn.Observation, reflect.Fact{ID: id, Text: "rule", FactType: "observation"})
		}
		return r, nil
	}
}

func (f *fixture) units(units map[string]map[string]any, chunks map[string]string) *[]string {
	read := &[]string{}
	f.svc.Units = func(_ context.Context, _ *engine.RequestContext, _, id string) (*pyjson.OrderedMap, error) {
		u, ok := units[id]
		if !ok {
			return nil, nil
		}
		m := pyjson.NewOrderedMap()
		for k, v := range u {
			m.Set(k, v)
		}
		return m, nil
	}
	f.svc.Chunks = func(_ context.Context, _ *engine.RequestContext, id string) (string, bool, error) {
		*read = append(*read, id)
		t, ok := chunks[id]
		return t, ok, nil
	}
	return read
}

func user(id, text string) Message      { return Message{ID: id, Role: "user", Content: text} }
func assistant(id, text string) Message { return Message{ID: id, Role: "assistant", Content: text} }

// edit is _edit: an edit call, its result, and the agent saying what it did.
func edit(n, newText string) []Message {
	args, _ := json.Marshal(map[string]string{"file_path": "p", "new_string": newText})
	callID := "c" + n
	return []Message{
		{ID: "e" + n, Role: "assistant", ToolCalls: []ToolCall{{ID: callID, Type: "function", Name: "Edit", Arguments: string(args)}}},
		{ID: "r" + n, Role: "tool", ToolCallID: &callID, Content: "ok"},
		assistant("s"+n, fmt.Sprintf("I changed p (%s) and will now run the whole test suite to check it.", n)),
	}
}

func live(thoughts, document bool) *Options {
	m := pyjson.NewOrderedMap()
	m.Set("thoughts", thoughts)
	m.Set("document", document)
	return &Options{Settings: m}
}

func (f *fixture) append(bank, sid string, req AppendRequest) *AppendResult {
	f.t.Helper()
	r, err := f.svc.Append(f.ctx, f.rc, bank, sid, req)
	if err != nil {
		f.t.Fatal(err)
	}
	var d *tasks.DeferOperation
	if err := f.svc.RunSync(f.ctx, bank, sid); err != nil && !errors.As(err, &d) {
		f.t.Fatal(err)
	}
	return r
}

func (f *fixture) get(bank, sid string) *apiresp.SessionDetail {
	f.t.Helper()
	d, err := f.svc.Get(f.ctx, f.rc, bank, sid)
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f *fixture) state(bank, sid string) *WatchState {
	f.t.Helper()
	var raw []byte
	if err := f.svc.withConn(f.ctx, func(c *tx.Conn) error {
		return c.QueryRow(f.ctx, `SELECT watch_state FROM public.sessions WHERE bank_id = $1 AND session_id = $2`, bank, sid).Scan(&raw)
	}); err != nil {
		f.t.Fatal(err)
	}
	return ParseWatchState(parseJSON(raw))
}

func newBank() string { return "sess-" + strings.ReplaceAll(ids.NewUUID().String(), "-", "")[:10] }
func newID() string   { return ids.NewUUID().String() }

func jsonOf(t *testing.T, v apiresp.Appender) string {
	t.Helper()
	b, err := v.AppendJSON(nil)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sp(a ...any) string { return strings.TrimSuffix(fmt.Sprintln(a...), "\n") }

// counted is a JSON object of counts, order aside (Python compares the dicts).
func counted(t *testing.T, v any) string {
	t.Helper()
	raw, ok := v.(string)
	if !ok {
		raw = jsonOf(t, v.(apiresp.Appender))
	}
	var m map[string]int
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(m)
}

func seqs(l []apiresp.SessionThought) []int {
	out := []int{}
	for _, n := range l {
		out = append(out, n.Seq)
	}
	return out
}

func eq[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func checkCheckTimeoutIsCountedAsError(t *testing.T) {
	f := newFixture(t)
	old := checkTimeout
	checkTimeout = 200 * time.Millisecond
	t.Cleanup(func() { checkTimeout = old })
	f.svc.Reflect = func(ctx context.Context, _ reflect.Request) (*reflect.ReflectResult, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return &reflect.ReflectResult{}, nil
		}
	}
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the rounding in pay/rounding.py")}, Session: live(true, false)})
	d := f.get(bank, "s1")
	eq(t, "outcomes", counted(t, d.Outcomes), counted(t, `{"error":1}`))
	eq(t, "thoughts", len(d.Thoughts), 0)
	eq(t, "checked", d.CheckedCount, 1)
}

func checkWithoutThoughtsNoCheckRuns(t *testing.T) {
	f := newFixture(t)
	f.answers(answer{"note", nil})
	r := f.append(newBank(), "s1", AppendRequest{Messages: []Message{user("a", "Fix the rounding bug in it")}})
	eq(t, "calls", len(f.calls), 0)
	eq(t, "thoughts", len(r.Thoughts), 0)
	eq(t, "checking", r.Checking, false)
}

func checkThoughtQueryIsAddedToEveryCheckUntilCleared(t *testing.T) {
	f := newFixture(t)
	f.answers()
	bank := newBank()
	rule := "Report recorded decisions verbatim; what the code does now is never a decision."
	empty := ""
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the rounding in pay/rounding.py")},
		State: &State{ThoughtQuery: &rule}, Session: live(true, false)})
	f.append(bank, "s1", AppendRequest{Messages: edit("1", "HALF_UP")})
	f.append(bank, "s1", AppendRequest{Messages: edit("2", "HALF_EVEN"), State: &State{ThoughtQuery: &empty}})
	want := []string{Question + "\n\nAlso: " + rule, Question + "\n\nAlso: " + rule, Question}
	eq(t, "calls", len(f.calls), 3)
	for i, c := range f.calls {
		eq(t, fmt.Sprintf("query %d", i), c.Query, want[i])
	}
}

func checkSecondRewordingOfRecentThoughtIsHeldBack(t *testing.T) {
	f := newFixture(t)
	f.answers(
		answer{"Before you change pay/rounding.py: half cents round down (HALF_DOWN), decided 2026-11-02.", []string{newID()}},
		answer{"Half cents round down in pay/rounding.py (HALF_DOWN), as decided 2026-11-02.", []string{newID()}},
		answer{"In pay/rounding.py half cents round down (HALF_DOWN), decided 2026-11-02.", []string{newID()}},
	)
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the rounding in pay/rounding.py")}, Session: live(true, false)})
	f.append(bank, "s1", AppendRequest{Messages: edit("1", "HALF_UP")})
	f.append(bank, "s1", AppendRequest{Messages: edit("2", "HALF_EVEN")})
	d := f.get(bank, "s1")
	eq(t, "calls", len(f.calls), 3)
	eq(t, "outcomes", counted(t, d.Outcomes), counted(t, `{"thought":2,"repeat":1}`))
	rep := d.RecentMoments[len(d.RecentMoments)-1]
	eq(t, "reason", *rep.RepeatReason, "recent")
	eq(t, "repeat_of", *rep.RepeatOf, d.Thoughts[0].Number)
}

func checkNoteIsDeliveredUntilAckedAndNeverRepeated(t *testing.T) {
	f := newFixture(t)
	m1, m2 := newID(), newID()
	f.answers(
		answer{"Before you change pay/rounding.py: half cents round down.", []string{m1}},
		answer{"You used HALF_UP; the rule is HALF_DOWN.", []string{m1, m2}},
		answer{"HALF_UP again: half cents round down here.", []string{m2}},
	)
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the rounding in pay/rounding.py")}, Session: live(true, false)})
	eq(t, "query", f.calls[0].Query, Question)
	eq(t, "exclude mental models", f.calls[0].ExcludeMentalModels, true)
	eq(t, "fact types", len(f.calls[0].FactTypes), 0)
	eq(t, "budget", f.calls[0].Budget, "low")
	eq(t, "max tokens", f.calls[0].MaxTokens, 600)
	d := f.get(bank, "s1")
	eq(t, "outcomes", counted(t, d.Outcomes), counted(t, `{"thought":1}`))
	eq(t, "seq/trigger", sp(d.Thoughts[0].Seq, d.Thoughts[0].Trigger), "1 request")
	eq(t, "memory ids", sp(d.Thoughts[0].MemoryIDs), sp([]string{m1}))
	eq(t, "delivered", d.Thoughts[0].DeliveredAt == nil, true)

	r := f.append(bank, "s1", AppendRequest{})
	eq(t, "handed", sp(seqs(r.Thoughts)), "[1]")
	eq(t, "text", strings.HasPrefix(r.Thoughts[0].Text, "Before you change"), true)
	handed := f.get(bank, "s1").Thoughts[0].DeliveredAt
	if handed == nil {
		t.Fatal("not marked delivered")
	}
	eq(t, "again", sp(seqs(f.append(bank, "s1", AppendRequest{}).Thoughts)), "[1]")
	eq(t, "first hand-off kept", f.get(bank, "s1").Thoughts[0].DeliveredAt.Time.Equal(handed.Time), true)
	one := int64(1)
	eq(t, "acked", len(f.append(bank, "s1", AppendRequest{AckedThought: &one}).Thoughts), 0)

	f.append(bank, "s1", AppendRequest{Messages: edit("1", "HALF_UP"), AckedThought: &one})
	r = f.append(bank, "s1", AppendRequest{AckedThought: &one})
	eq(t, "second", sp(len(r.Thoughts), r.Thoughts[0].Text), "1 You used HALF_UP; the rule is HALF_DOWN.")
	eq(t, "told", strings.Contains(*f.calls[1].Context, "ALREADY TOLD ME:\nBefore you change pay/rounding.py"), true)
	eq(t, "edit in context", strings.Contains(*f.calls[1].Context, `"new_string": "HALF_UP"`), true)

	f.append(bank, "s1", AppendRequest{Messages: edit("2", "HALF_UP  # still")})
	eq(t, "both told", strings.Contains(*f.calls[2].Context, "You used HALF_UP; the rule is HALF_DOWN."), true)
	d = f.get(bank, "s1")
	eq(t, "outcomes", counted(t, d.Outcomes), counted(t, `{"thought":2,"repeat":1}`))
	eq(t, "counts", sp(d.CheckedCount, d.ThoughtCount, d.Checking), "3 2 false")
	rep := d.RecentMoments[len(d.RecentMoments)-1]
	eq(t, "reason", *rep.RepeatReason, "same_memories")
	eq(t, "repeat_of", *rep.RepeatOf, d.Thoughts[1].Number)
	if rep.FromSeq == nil || rep.TurnSeq == nil || *rep.FromSeq > *rep.TurnSeq {
		t.Fatalf("from_seq %v turn_seq %v", rep.FromSeq, rep.TurnSeq)
	}
	eq(t, "held words", *rep.Thought, "HALF_UP again: half cents round down here.")
	eq(t, "steps", rep.Steps != nil && *rep.Steps > 0, true)
	eq(t, "acked thought", d.AckedThought, 1)
}

func checkClientThatLostItsAckIsNotHandedOldNotesAgain(t *testing.T) {
	f := newFixture(t)
	f.answers(answer{"Half cents round down.", []string{newID()}})
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the half cent rounding in pay/rounding.py")}, Session: live(true, false)})
	eq(t, "handed", sp(seqs(f.append(bank, "s1", AppendRequest{}).Thoughts)), "[1]")
	one, zero := int64(1), int64(0)
	f.append(bank, "s1", AppendRequest{AckedThought: &one})
	eq(t, "poll ack 0", len(f.append(bank, "s1", AppendRequest{AckedThought: &zero}).Thoughts), 0)
	eq(t, "append ack 0", len(f.append(bank, "s1", AppendRequest{Messages: []Message{assistant("3", "Done.")}, AckedThought: &zero}).Thoughts), 0)
}

func checkEmptyAnswerIsCountedSilent(t *testing.T) {
	f := newFixture(t)
	f.answers(answer{"", nil})
	bank := newBank()
	r := f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the rounding bug in it")}, Session: live(true, true)})
	d := f.get(bank, "s1")
	eq(t, "outcomes", counted(t, d.Outcomes), counted(t, `{"silent":1}`))
	eq(t, "checked", d.CheckedCount, 1)
	eq(t, "thoughts", len(r.Thoughts), 0)
}

func checkFailedCheckIsCountedAndTheSessionGoesOn(t *testing.T) {
	f := newFixture(t)
	f.svc.Reflect = func(context.Context, reflect.Request) (*reflect.ReflectResult, error) {
		return nil, errors.New("provider down")
	}
	bank := newBank()
	r := f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the rounding bug in it")}, Session: live(true, true)})
	d := f.get(bank, "s1")
	eq(t, "outcomes", counted(t, d.Outcomes), counted(t, `{"error":1}`))
	eq(t, "thoughts", len(r.Thoughts), 0)
	eq(t, "messages", d.MessageCount, 1)
}

func checkNoteSentWordForWordIsARepeat(t *testing.T) {
	f := newFixture(t)
	rule := "Before you change units.py: K is 1024, never 1000."
	f.answers(answer{rule, []string{newID()}}, answer{rule, []string{newID()}})
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the unit sizes in units.py")}, Session: live(true, false)})
	f.append(bank, "s1", AppendRequest{Messages: edit("1", "K = 1000")})
	d := f.get(bank, "s1")
	eq(t, "outcomes", counted(t, d.Outcomes), counted(t, `{"thought":1,"repeat":1}`))
	eq(t, "texts", sp(len(d.Thoughts), d.Thoughts[0].Text), "1 "+rule)
}

func checkNoteRestingOnThisSessionsOwnTurnsIsNotSent(t *testing.T) {
	for _, c := range []struct {
		sources []string
		noted   bool
	}{{[]string{"session:s1"}, false}, {[]string{"session:s1", "chat:past"}, true}, {[]string{"chat:past"}, true}} {
		t.Run(strings.Join(c.sources, ","), func(t *testing.T) {
			f := newFixture(t)
			own, past := newID(), newID()
			f.answers(answer{"Before you change bar.js: totals are in points.", []string{past, own}})
			srcIDs := []any{}
			units := map[string]map[string]any{past: {"document_id": "chat:older"}}
			for i, d := range c.sources {
				id := fmt.Sprintf("src%d", i)
				srcIDs = append(srcIDs, id)
				units[id] = map[string]any{"document_id": d}
			}
			units[own] = map[string]any{"document_id": nil, "source_memory_ids": srcIDs}
			f.units(units, nil)
			bank := newBank()
			f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the totals in bar.js")}, Session: live(true, false)})
			want := `{"repeat":1}`
			if c.noted {
				want = `{"thought":1}`
			}
			eq(t, "outcomes", counted(t, f.get(bank, "s1").Outcomes), counted(t, want))
		})
	}
}

func checkNoteIsQuotedFromTheChunkThatStatesItsRule(t *testing.T) {
	f := newFixture(t)
	read := f.units(map[string]map[string]any{
		"obs": {"text": "Each query gets a fresh session.", "source_memory_ids": []any{"new", "old"}},
		"new": {"chunk_id": "k-new", "document_id": "doc-new", "mentioned_at": "2026-10-23T10:00:00Z"},
		"old": {"chunk_id": "k-old", "document_id": "doc-old", "mentioned_at": "2026-10-20T10:00:00Z"},
	}, map[string]string{
		"k-new": "The bucket is not created by CI, so each environment needs a manual step.",
		"k-old": `{"role": "user", "content": "Each query creates a fresh query session, with one query at a time."}`,
	})
	src := f.svc.sourceOf(f.ctx, f.rc, newBank(), []string{"obs"}, "Revert the shared session: each query creates a fresh query session.", "")
	if src == nil {
		t.Fatal("no source")
	}
	eq(t, "document", src.source.DocumentID, "doc-old")
	eq(t, "quote", src.source.Quote, "Each query creates a fresh query session, with one query at a time.")
	eq(t, "read", sp(*read), "[k-new k-old]")
}

func checkNoteIsSourcedFromTheMemoryThatStatesIt(t *testing.T) {
	f := newFixture(t)
	f.units(map[string]map[string]any{
		"about": {"text": "merge_records concatenates disjoint lists.", "chunk_id": "k1", "document_id": "git:abc"},
		"rule":  {"text": "On a duplicate key the record with more non-empty fields is kept.", "chunk_id": "k2", "document_id": "chat:1"},
	}, map[string]string{
		"k1": "feat: add crmsync module. merge_records concatenates disjoint lists of records.",
		"k2": "Keep the record with more non-empty fields on a duplicate key, the CRM one on a tie.",
	})
	src := f.svc.sourceOf(f.ctx, f.rc, newBank(), []string{"about", "rule"}, "On a duplicate key, the record with more non-empty fields is kept.", "")
	if src == nil {
		t.Fatal("no source")
	}
	eq(t, "document", src.source.DocumentID, "chat:1")
	eq(t, "quote", strings.HasPrefix(src.source.Quote, "Keep the record"), true)
}

func checkWeakQuoteIsDroppedAndTheDocumentIsNamed(t *testing.T) {
	f := newFixture(t)
	f.units(map[string]map[string]any{"m": {"text": "csv files are served as text/csv.", "chunk_id": "k", "document_id": "chat:1"}},
		map[string]string{"k": "Tables use thead and tbody for csv exports."})
	src := f.svc.sourceOf(f.ctx, f.rc, newBank(), []string{"m"}, "Serve .csv as text/csv, never octet-stream.", "")
	eq(t, "source", sp(src.source.DocumentID, "|", src.source.Quote), "chat:1 | ")

	f.units(map[string]map[string]any{"m": {"text": "CRLF line endings.", "chunk_id": "k", "document_id": "chat:1"}},
		map[string]string{"k": "nothing relevant here at all, honestly"})
	src = f.svc.sourceOf(f.ctx, f.rc, newBank(), []string{"m"}, "The ERP format uses CRLF line endings.", "")
	eq(t, "no quote", sp(src.source.DocumentID, "|", src.source.Quote), "chat:1 | ")
	eq(t, "gone", f.svc.sourceOf(f.ctx, f.rc, newBank(), []string{"gone"}, "anything", "") == nil, true)
}

func checkSentenceTheAgentAlreadySeesIsNotTheQuote(t *testing.T) {
	f := newFixture(t)
	f.units(map[string]map[string]any{
		"code": {"text": `merge_records keys on key = (rec["email"], rec["updated"]).`, "chunk_id": "k1", "document_id": "git:abc"},
		"rule": {"text": "Duplicates are the same email case-insensitively on the same day.", "chunk_id": "k2", "document_id": "chat:1"},
	}, map[string]string{
		"k1": "def merge_records(primary, incoming):\n    key = (rec[\"email\"], rec[\"updated\"])",
		"k2": "Duplicates are the same email case-insensitively on the same day, most-filled record wins.",
	})
	note := `Your code uses key = (rec["email"], rec["updated"]); duplicates are the same email on the same day.`
	seen := "MY REQUEST: fix dedupe. FILE crmsync/dedupe.py:\n    key = (rec[\"email\"], rec[\"updated\"])"
	src := f.svc.sourceOf(f.ctx, f.rc, newBank(), []string{"code", "rule"}, note, seen)
	eq(t, "document", src.source.DocumentID, "chat:1")
	eq(t, "quote", strings.HasPrefix(src.source.Quote, "Duplicates"), true)
}

func checkSentNoteCarriesItsQuotedSource(t *testing.T) {
	f := newFixture(t)
	f.units(map[string]map[string]any{"m1": {"text": "Half cents round down.", "chunk_id": "k", "document_id": "chat:pay"}},
		map[string]string{"k": "We agreed: half cents round down, always."})
	f.answers(answer{"Before you change pay/rounding.py: half cents round down.", []string{"m1"}})
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the half cent rounding in pay/rounding.py")}, Session: live(true, false)})
	r := f.append(bank, "s1", AppendRequest{})
	eq(t, "delivered", len(r.Thoughts), 1)
	src := r.Thoughts[0].Source
	eq(t, "source", sp(src.DocumentID, "|", src.Quote), "chat:pay | We agreed: half cents round down, always.")
}

func checkWrongVerdictMutesTheNoteAndALaterCreditWins(t *testing.T) {
	f := newFixture(t)
	f.answers(answer{"Before you change units.py: K is 1000.", []string{newID()}})
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("u", "Fix the unit sizes in units.py")}, Session: live(true, false)})
	n := f.get(bank, "s1").Thoughts[0]
	f.append(bank, "s1", AppendRequest{Messages: []Message{assistant("a", fmt.Sprintf("🧠 Hindsight thought #%d said K is 1000. Wrong: the commit sets 1024.", n.Number))}})
	st := f.state(bank, "s1")
	eq(t, "set aside", sp(st.SetAside), sp([]int{n.Number}))
	f.append(bank, "s1", AppendRequest{Messages: []Message{assistant("b", fmt.Sprintf("> 🧠 **Thanks to Hindsight thought #%d**, I kept K after all.", n.Number))}})
	d := f.get(bank, "s1")
	eq(t, "verdicts", jsonOf(t, d.Verdicts), `{"used":1,"outdated":0}`)
	eq(t, "verdict", d.Thoughts[0].Feedback.Verdict, "used")
	st = f.state(bank, "s1")
	eq(t, "cleared", len(st.SetAside), 0)
}

func checkNotesAreNumberedAcrossTheBankAndFoundByNumber(t *testing.T) {
	f := newFixture(t)
	f.answers(answer{"Before you change units.py: K is 1024.", []string{newID()}}, answer{"Before you change units.py: K is 1024.", []string{newID()}})
	bank := newBank()
	numbers := map[string]int{}
	for _, sid := range []string{"s1", "s2"} {
		f.append(bank, sid, AppendRequest{Messages: []Message{user("u", "Fix the unit sizes in units.py")}, Session: live(true, false)})
		th := f.get(bank, sid).Thoughts
		eq(t, sid+" seq", th[0].Seq, 1)
		numbers[sid] = th[0].Number
	}
	eq(t, "consecutive", numbers["s2"], numbers["s1"]+1)
	for _, q := range []string{fmt.Sprintf("#%d", numbers["s2"]), sp(numbers["s2"])} {
		l, err := f.svc.List(f.ctx, f.rc, bank, ListQuery{Limit: 50, Q: &q})
		if err != nil {
			t.Fatal(err)
		}
		eq(t, q, sp(len(l.Items), l.Items[0].SessionID), "1 s2")
	}
	q := "#999999"
	l, err := f.svc.List(f.ctx, f.rc, bank, ListQuery{Limit: 50, Q: &q})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "none", len(l.Items), 0)
}

func checkNoteKeepsEveryStepAndEachCheckLeavesAShortRecord(t *testing.T) {
	f := newFixture(t)
	note := "Before you change pay/rounding.py: half cents round down."
	mid := newID()
	f.answers(answer{note, []string{mid}}, answer{"", nil})
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the half cent rounding in pay/rounding.py")}, Session: live(true, false)})
	f.append(bank, "s1", AppendRequest{Messages: edit("2", "def round_half(x): ...")})
	d := f.get(bank, "s1")
	eq(t, "thoughts", len(d.Thoughts), 1)
	sent := d.Thoughts[0]
	eq(t, "moment", sent.Moment, "Fix the half cent rounding in pay/rounding.py")
	tr := sent.Trace
	eq(t, "question/answer", sp(tr.Question == Question, tr.Answer), "true "+note)
	eq(t, "context", strings.Contains(tr.Context, "Fix the half cent rounding"), true)
	eq(t, "memories", sp(len(tr.Memories), tr.Memories[0].ID), "1 "+mid)
	eq(t, "steps", len(tr.Steps), 1)
	step := tr.Steps[0]
	eq(t, "step", sp(step.Kind, step.Ms, *step.InputTokens, *step.OutputTokens), "final 5 100 10")
	eq(t, "trace id", *tr.TraceID != "" && *tr.TraceID == f.trace[0], true)
	for _, c := range f.calls {
		eq(t, "call cap", *c.MaxLLMCalls, 3)
	}
	eq(t, "moments", len(d.RecentMoments), 2)
	m0, m1 := d.RecentMoments[0], d.RecentMoments[1]
	eq(t, "first", sp(m0.Trigger, m0.Outcome, *m0.ThoughtNumber), sp("request thought", sent.Number))
	eq(t, "second", sp(m1.Trigger, m1.Outcome, m1.ThoughtNumber == nil), "work silent true")
	eq(t, "label", strings.HasPrefix(m1.Moment, "agent said: I changed p (2)"), true)
	eq(t, "thought trace not on record", m0.Trace == nil, true)
	eq(t, "silent trace", sp(m1.Trace.Question == Question, m1.Trace.Answer == "", strings.Contains(m1.Trace.Context, "agent said: I changed p (2)")), "true true true")
	eq(t, "own trace", *m1.Trace.TraceID == f.trace[1] && f.trace[1] != f.trace[0], true)
}

func checkNewSessionStillHearsWhatAnEarlierOneSetAside(t *testing.T) {
	f := newFixture(t)
	note := "Before you touch runs/: they are outside the cleanup rules."
	id := newID()
	f.answers(answer{note, []string{id}}, answer{note, []string{id}})
	bank := newBank()
	job := AppendRequest{Messages: []Message{user("1", "You are running the scheduled job 'disk-guard'. Read JOB.md and do what it says. Write runs/1/summary.md.")},
		Session: live(true, false)}
	f.append(bank, "run1", job)
	first := f.get(bank, "run1").Thoughts[0]
	f.append(bank, "run1", AppendRequest{Messages: []Message{assistant("a", fmt.Sprintf("> 🧠 Hindsight thought #%d — runs/ rules; no change: other task.", first.Number))}})
	eq(t, "set aside in run1", sp(f.state(bank, "run1").SetAside), sp([]int{first.Number}))
	f.answers(answer{note, []string{id}})
	f.calls = nil
	f.append(bank, "run2", job)
	th := f.get(bank, "run2").Thoughts
	eq(t, "thoughts", len(th), 1)
	eq(t, "text", th[0].Text, note)
	eq(t, "not told", strings.Contains(*f.calls[0].Context, note), false)
}

func checkActivityTimesThePromptsAndThoughts(t *testing.T) {
	f := newFixture(t)
	f.answers(answer{"Before you change units.py: K is 1024.", []string{newID()}}, answer{"Email is never masked.", []string{newID()}})
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("u", "Fix the unit sizes in units.py")}, Session: live(true, false)})
	f.append(bank, "s1", AppendRequest{Messages: edit("1", "mask(email)")})
	th := f.get(bank, "s1").Thoughts
	f.append(bank, "s1", AppendRequest{Messages: []Message{assistant("a", fmt.Sprintf(
		"> 🧠 **Thanks to Hindsight thought #%d**, I kept K at 1024.\n> 🧠 Hindsight thought #%d — email masking; no change: no email here.", th[0].Number, th[1].Number))}})
	f.append(bank, "s2", AppendRequest{Messages: []Message{user("u", "Deploy it")}, Session: live(false, false)})

	activity := func(q ActivityQuery) (*apiresp.SessionActivity, int, map[string]int) {
		a, err := f.svc.Activity(f.ctx, f.rc, bank, q)
		if err != nil {
			t.Fatal(err)
		}
		turns, verdicts := 0, map[string]int{}
		for _, b := range a.Turns {
			turns += b.Count
			eq(t, "bucket boundary", b.At.Time.Minute()%q.BucketMinutes, 0)
		}
		for _, b := range a.Thoughts {
			v := "none"
			if b.Verdict != nil {
				v = *b.Verdict
			}
			verdicts[v] += b.Count
		}
		return a, turns, verdicts
	}
	s1, s2 := "s1", "s2"
	_, turns, verdicts := activity(ActivityQuery{Role: "user", BucketMinutes: 5})
	eq(t, "bank", sp(turns, verdicts), "2 map[all_clear:1 used:1]")
	all, _, err := f.svc.ReadTurns(f.ctx, f.rc, bank, "s1", 1, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	_, turns, verdicts = activity(ActivityQuery{SessionID: &s1, BucketMinutes: 1})
	eq(t, "s1", sp(turns, len(verdicts)), sp(len(all), 2))
	a, turns, _ := activity(ActivityQuery{SessionID: &s2, Role: "user", BucketMinutes: 5})
	eq(t, "s2", sp(turns, len(a.Thoughts)), "1 0")
	later := time.Now().Add(time.Minute)
	a, _, _ = activity(ActivityQuery{Role: "user", BucketMinutes: 5, Start: &later})
	eq(t, "later", len(a.Turns)+len(a.Thoughts), 0)
	nope := "nope"
	if _, err := f.svc.Activity(f.ctx, f.rc, bank, ActivityQuery{SessionID: &nope, Role: "user", BucketMinutes: 5}); err == nil {
		t.Fatal("a missing session is not an error")
	}
}

func checkThoughtsWorkWithoutADocument(t *testing.T) {
	f := newFixture(t)
	f.answers(answer{"K is 1024 here.", []string{newID()}})
	bank := newBank()
	r := f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the unit sizes in units.py")}, TurnEnd: true, Session: live(true, false)})
	d := f.get(bank, "s1")
	eq(t, "thought", sp(len(d.Thoughts), d.Thoughts[0].Text, *d.Thoughts[0].TurnSeq), "1 K is 1024 here. 1")
	eq(t, "none on first append", len(r.Thoughts), 0)
	eq(t, "handed", f.append(bank, "s1", AppendRequest{}).Thoughts[0].Text, "K is 1024 here.")
}

func checkMomentSetAsideBeforeAnyCheckIsKeptWithWhy(t *testing.T) {
	f := newFixture(t)
	f.answers()
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{
		assistant("1", "I will clean the build folder and then redeploy the service."),
		user("2", "Stop, update the changelog for the release first"),
	}, Session: live(true, false)})
	d := f.get(bank, "s1")
	eq(t, "moments", len(d.RecentMoments), 2)
	passed, checked := d.RecentMoments[0], d.RecentMoments[1]
	eq(t, "passed", sp(passed.Trigger, "|", passed.Outcome), "work | not checked: a new request came first")
	eq(t, "turns", sp(*passed.TurnSeq, *checked.TurnSeq), "1 2")
	eq(t, "passed times", sp(passed.SeenAt != nil, passed.StartedAt == nil), "true true")
	eq(t, "checked", sp(checked.Trigger, "|", checked.Outcome), "request | silent")
	if checked.StartedAt.Time.Before(checked.SeenAt.Time) || checked.At.Time.Before(checked.StartedAt.Time) {
		t.Fatalf("seen %v started %v at %v", checked.SeenAt, checked.StartedAt, checked.At)
	}
	eq(t, "outcomes", counted(t, d.Outcomes), counted(t, `{"not checked: a new request came first":1,"silent":1}`))
	eq(t, "checked count", d.CheckedCount, 1)
}

func checkThoughtNumbersKeepCountingAfterOldRowsAreGone(t *testing.T) {
	f := newFixture(t)
	f.answers(answer{"Half cents round down.", []string{newID()}}, answer{"K is 1024.", []string{newID()}})
	bank := newBank()
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("1", "Fix the rounding bug in pay/rounding.py please")}, Session: live(true, false)})
	if err := f.svc.withConn(f.ctx, func(c *tx.Conn) error {
		_, err := c.Exec(f.ctx, `DELETE FROM public.session_moments WHERE bank_id = $1`, bank)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.append(bank, "s1", AppendRequest{Messages: []Message{user("2", "Now fix the unit sizes in units.py too")}})
	th := f.get(bank, "s1").Thoughts
	eq(t, "seqs", sp(len(th), th[0].Seq), "1 2")
}

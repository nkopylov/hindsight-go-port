package sessions

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// The watcher's limits (engine/sessions/watch.py).
const (
	MinRequestWords  = 5
	SetAsideKept     = 20
	SentKept         = 100
	SentMemoriesKept = 300
	RequestFileCap   = 8000
	RequestFilesCap  = 24000
	RequestFileSep   = "\n\n(next file my request points to)\n"
	ResultCap        = 8000
	ActionsPerCheck  = 5
	BatchCap         = 6000
	ActionCap        = 600
	RecentSteps      = 12
	JudgedKeys       = 200
	OpenToolCalls    = 64
	FilesKept        = 200
	CutMark          = " [… shortened by the watcher, not by the agent]"
	SameClaim        = 0.7
	SpentClaim       = 0.5
	RecentRewordS    = 600
	RecentReminders  = 1
)

// Question is the open question every check asks reflect.
const Question = "Here is what I'm working on and what I just did or said. What do you know from memory that could help " +
	"my latest step: a fact, a name, where something lives, how we did it before, what was tried and how it " +
	"went, a rule we follow? Search for what my latest step needs (something I am missing, unsure about, " +
	"about to try or got stuck on), not for my request in general. Never tell me what I just did, said or " +
	"asked, nor what my request already says: only what I can't see. Always say where it comes from, in " +
	"words: when, in which work (a commit, a conversation, an issue) or for what, and who decided it if memory " +
	"says; never as a memory id. How something else was done is a " +
	"precedent for my work, not an instruction for it: say so. If my step seems to break a rule, say so only " +
	"when what I did shows it (name the command or change), quote the whole rule with its conditions, and " +
	"never cite a step or line the source does not show; my own request outranks a rule's default. " +
	"Tell me in at most 200 words, plainly, as a " +
	"teammate would, copying exact values and quotes verbatim. If memory holds nothing that helps this step, " +
	"reply with nothing. I am the agent doing this work: speak to me as 'you'."

var (
	slashOrURL  = pyre.MustCompile(`(?<!\S)/[\w:.-]+|https?://\S+`)
	workWord    = pyre.MustCompile(`[^\W_][\w'-]*`)
	requestFile = pyre.MustCompile(`[\w./~-]+\.(?:md|txt|ya?ml|json|toml)\b`)
	ownNoteMark = pyre.MustCompile(`Hindsight thought #\d+:`)
	wordsRE     = pyre.MustCompile(`[a-z_][a-z0-9_]{2,}|\d+(?:\.\d+)?`)
	sentenceCut = pyre.MustCompile(`(?<=[.!?])\s+|\n+`)
	refIDRE     = pyre.MustCompile(`(?:\s+(?:in|from))?\s*[(\[]?\s*REF-ID:?\s*[\w:.-]+[)\]]?`)
	uuidPart    = "`?\\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\\b`?"
	uuidsRE     = pyre.MustCompile(`\s*(?:(?:Observation|Commit|Memory|memory)\s+)?` + uuidPart + `(?:\s*,\s*(?:(?:Observation|Commit|Memory|memory)\s+)?` + uuidPart + `)*`)
	emptyParens = pyre.MustCompile(`\s*\((?:\s*(?:mentioned in|in|see|from)?\s*[,;]?\s*)*\)`)
	danglingRef = pyre.MustCompile(`,?\s*(?:mentioned in|in|see|from)\s*\)`)
	spaceBefore = pyre.MustCompile(`[ \t]+([,.;:])`)
	noProblemRE = pyre.MustCompile(`(?i)no longer holds|replaces? (?:the|that|this) (?:recorded )?(?:rule|decision)|(?:is being )?followed by your` +
		`|follows? (?:your|the) (?:request|decision|rule)|cannot (?:tell|determine)|does not contradict` +
		`|no conflict|nothing (?:conflicts|to flag)` +
		`|^\s*(?:nothing in memory|i (?:do not|don't) have any)|memory (?:holds|has) nothing`)
	instructionFileRE = pyre.MustCompile(`(?i)\b(?:JOB|CLAUDE|AGENTS|SKILL)\.md\b`)
	conflictRE        = pyre.MustCompile(`(?i)\b(?:violat\w*|break\w*|fails?|but|instead|mandates|contradict\w*|against)\b`)
)

// FileChange is one file the work changed, by name and size of change.
type FileChange struct {
	Path    string
	Added   int
	Removed int
}

func (f FileChange) dump() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("path", f.Path)
	m.Set("added", int64(f.Added))
	m.Set("removed", int64(f.Removed))
	return m
}

func fileOf(v any) FileChange {
	m, _ := v.(*pyjson.OrderedMap)
	p, _ := get(m, "path").(string)
	return FileChange{Path: p, Added: intOf(get(m, "added")), Removed: intOf(get(m, "removed"))}
}

// Pending is the moment waiting for its check.
type Pending struct {
	Trigger string
	Text    string
	Seq     int64
	FromSeq int64
	At      string
}

// Passed is a moment the watcher saw and will not check.
type Passed struct {
	Trigger, Text, At, Reason string
	Seq, FromSeq              int64
}

type openCall struct {
	id, tool string
	input    *pyjson.OrderedMap
}

// WatchState is what the watcher keeps per session between appends (the watch_state column).
type WatchState struct {
	Recent       []string
	tools        []openCall
	Pending      *Pending
	Goal         string
	EarlierGoals []string
	Files        []FileChange
	ThoughtQuery string
	Sent         []string
	SentMemories []string
	Judged       []string
	SetAside     []int
	FoundWrong   []int
	// RequestFile lives in the session's own column, not in the JSON.
	RequestFile  string
	Batch        []string
	BatchFrom    int64
	BatchActions int
	BatchReady   bool
	Inherited    bool
}

func (s *WatchState) setTool(id, tool string, input *pyjson.OrderedMap) {
	for i := range s.tools {
		if s.tools[i].id == id {
			s.tools[i].tool, s.tools[i].input = tool, input
			return
		}
	}
	s.tools = append(s.tools, openCall{id: id, tool: tool, input: input})
}

func (s *WatchState) popTool(id string) (string, *pyjson.OrderedMap) {
	for i, c := range s.tools {
		if c.id == id {
			s.tools = slices.Delete(s.tools, i, i+1)
			return c.tool, c.input
		}
	}
	return "", pyjson.NewOrderedMap()
}

func strList(l []string) []any { return stringsAny(l) }

func intList(l []int) []any {
	out := make([]any, len(l))
	for i, n := range l {
		out[i] = int64(n)
	}
	return out
}

func (p *Pending) dump() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("trigger", p.Trigger)
	m.Set("text", p.Text)
	m.Set("seq", p.Seq)
	m.Set("from_seq", p.FromSeq)
	m.Set("at", p.At)
	return m
}

// Dump is model_dump(): request_file left out.
func (s *WatchState) Dump() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("recent", strList(s.Recent))
	tools := pyjson.NewOrderedMap()
	for _, c := range s.tools {
		in := c.input
		if in == nil {
			in = pyjson.NewOrderedMap()
		}
		tools.Set(c.id, []any{c.tool, in})
	}
	m.Set("tools", tools)
	if s.Pending == nil {
		m.Set("pending", nil)
	} else {
		m.Set("pending", s.Pending.dump())
	}
	m.Set("goal", s.Goal)
	m.Set("earlier_goals", strList(s.EarlierGoals))
	files := make([]any, len(s.Files))
	for i, f := range s.Files {
		files[i] = f.dump()
	}
	m.Set("files", files)
	m.Set("thought_query", s.ThoughtQuery)
	m.Set("sent", strList(s.Sent))
	m.Set("sent_memories", strList(s.SentMemories))
	m.Set("judged", strList(s.Judged))
	m.Set("set_aside", intList(s.SetAside))
	m.Set("found_wrong", intList(s.FoundWrong))
	m.Set("batch", strList(s.Batch))
	m.Set("batch_from", s.BatchFrom)
	m.Set("batch_actions", int64(s.BatchActions))
	m.Set("batch_ready", s.BatchReady)
	m.Set("inherited", s.Inherited)
	return m
}

// JSON is model_dump_json().
func (s *WatchState) JSON() string { return compactJSON(s.Dump()) }

func int64Of(v any) int64 { return int64(intOf(v)) }

func intsOf(v any) []int {
	l, _ := v.([]any)
	out := make([]int, 0, len(l))
	for _, x := range l {
		out = append(out, intOf(x))
	}
	return out
}

// ParseWatchState is WatchState.model_validate of the stored JSON (missing keys take defaults).
func ParseWatchState(v any) *WatchState {
	m, _ := v.(*pyjson.OrderedMap)
	s := &WatchState{}
	if m == nil {
		return s
	}
	s.Recent = anyStrings(get(m, "recent"))
	if t, ok := get(m, "tools").(*pyjson.OrderedMap); ok {
		for id, pair := range t.All() {
			l, _ := pair.([]any)
			var tool string
			in := pyjson.NewOrderedMap()
			if len(l) == 2 {
				tool, _ = l[0].(string)
				if x, ok := l[1].(*pyjson.OrderedMap); ok {
					in = x
				}
			}
			s.tools = append(s.tools, openCall{id: id, tool: tool, input: in})
		}
	}
	if p, ok := get(m, "pending").(*pyjson.OrderedMap); ok {
		s.Pending = &Pending{Seq: int64Of(get(p, "seq")), FromSeq: int64Of(get(p, "from_seq"))}
		s.Pending.Trigger, _ = get(p, "trigger").(string)
		s.Pending.Text, _ = get(p, "text").(string)
		s.Pending.At, _ = get(p, "at").(string)
	}
	s.Goal, _ = get(m, "goal").(string)
	s.EarlierGoals = anyStrings(get(m, "earlier_goals"))
	if l, ok := get(m, "files").([]any); ok {
		for _, f := range l {
			s.Files = append(s.Files, fileOf(f))
		}
	}
	s.ThoughtQuery, _ = get(m, "thought_query").(string)
	s.Sent = anyStrings(get(m, "sent"))
	s.SentMemories = anyStrings(get(m, "sent_memories"))
	s.Judged = anyStrings(get(m, "judged"))
	s.SetAside = intsOf(get(m, "set_aside"))
	s.FoundWrong = intsOf(get(m, "found_wrong"))
	s.Batch = anyStrings(get(m, "batch"))
	s.BatchFrom = int64Of(get(m, "batch_from"))
	s.BatchActions = intOf(get(m, "batch_actions"))
	s.BatchReady, _ = get(m, "batch_ready").(bool)
	s.Inherited, _ = get(m, "inherited").(bool)
	return s
}

// Step is one session event as the watcher reads it.
type Step struct {
	Kind  string
	Text  string
	ID    string
	Tool  string
	Input *pyjson.OrderedMap
	Error bool
}

// Event is one thing a message holds: what was said, a tool call, a tool result.
type Event struct {
	Kind    string
	Role    string
	Text    string
	CallID  string
	Tool    string
	Input   *pyjson.OrderedMap
	IsError bool
}

// Moment is a pending moment taken for its check.
type Moment struct {
	Trigger string
	Text    string
	Recent  []string
	Files   []FileChange
	Seq     int64
	FromSeq int64
	SeenAt  string
}

func clip(s string, n int) string {
	if pyfmt.Len(s) <= n {
		return s
	}
	return pyfmt.Slice(s, 0, n) + CutMark
}

// StepOf is step_of.
func StepOf(e Event) *Step {
	switch e.Kind {
	case "message":
		if e.Role == "user" {
			return &Step{Kind: "ask", Text: clip(e.Text, 4000)}
		}
		if e.Role == "assistant" && e.Text != "" {
			return &Step{Kind: "say", Text: clip(e.Text, 3000)}
		}
		return nil
	case "tool_call":
		in := e.Input
		if in == nil {
			in = pyjson.NewOrderedMap()
		}
		return &Step{Kind: "tool", ID: e.CallID, Tool: e.Tool, Input: in}
	case "tool_result":
		return &Step{Kind: "result", ID: e.CallID, Text: clip(e.Text, ResultCap), Error: e.IsError}
	case "turn_end":
		return &Step{Kind: "end"}
	}
	return nil
}

func findAll(re *pyre.Regexp, s string) []string {
	ms := re.FindIter(s, 0, -1)
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Text()
	}
	return out
}

func fileTheRequestNames(goal string, in *pyjson.OrderedMap) string {
	var values []string
	if in != nil {
		for _, v := range in.All() {
			if s, ok := v.(string); ok {
				values = append(values, s)
			}
		}
	}
	for _, path := range findAll(requestFile, goal) {
		base := path
		if i := strings.LastIndex(path, "/"); i >= 0 {
			base = path[i+1:]
		}
		for _, v := range values {
			if strings.Contains(v, path) || strings.Contains(v, base) {
				return path
			}
		}
	}
	return ""
}

func addRequestFile(files, path, text string) string {
	var blocks []string
	if files != "" {
		for _, b := range strings.Split(files, RequestFileSep) {
			if b != "" {
				blocks = append(blocks, b)
			}
		}
	}
	read := path + ":\n" + text
	found := false
	for i, b := range blocks {
		if strings.HasPrefix(b, path+":\n") {
			if pyfmt.Len(read) > pyfmt.Len(b) {
				blocks[i] = read
			}
			found = true
			break
		}
	}
	if !found {
		total := 0
		for _, b := range blocks {
			total += pyfmt.Len(b)
		}
		if total+pyfmt.Len(read) <= RequestFilesCap {
			blocks = append(blocks, read)
		}
	}
	return strings.Join(blocks, RequestFileSep)
}

func isOwnNote(s *WatchState, text string) bool {
	if ownNoteMark.Search(text, 0) != nil {
		return true
	}
	for _, sent := range s.Sent {
		if pyfmt.Len(sent) >= 40 && strings.Contains(text, pyfmt.Slice(sent, 0, 80)) {
			return true
		}
	}
	return false
}

func lastN[T any](l []T, n int) []T {
	if len(l) > n {
		return slices.Clone(l[len(l)-n:])
	}
	return l
}

func (s *WatchState) remember(line string) { s.Recent = lastN(append(s.Recent, line), RecentSteps) }

func tail(text string) string {
	n := pyfmt.Len(text)
	if n <= BatchCap {
		return text
	}
	return pyfmt.Slice(text, n-BatchCap, n)
}

func argsJSON(in *pyjson.OrderedMap) string {
	if in == nil {
		in = pyjson.NewOrderedMap()
	}
	s, err := pyjson.Dumps(in, pyjson.Options{DefaultStr: true})
	if err != nil {
		return "{}"
	}
	return s
}

// ReadStep is read_step: one step into the state; returns the moments it leaves unchecked.
func ReadStep(s *WatchState, st *Step, seq int64, at string) []Passed {
	var line string
	switch st.Kind {
	case "end":
		s.Batch, s.BatchActions, s.BatchReady = nil, 0, false
		return nil
	case "ask":
		if isOwnNote(s, st.Text) || strings.HasPrefix(st.Text, "<") {
			return nil
		}
		s.remember("the user asked: " + clip(st.Text, 200))
		if s.Goal != "" {
			s.EarlierGoals = lastN(append(s.EarlierGoals, clip(s.Goal, 1000)), 2)
		}
		s.Goal = st.Text
		s.RequestFile = ""
		s.Batch, s.BatchActions, s.BatchReady = nil, 0, false
		replaced := s.Pending
		s.Pending = &Pending{Trigger: "request", Text: st.Text, Seq: seq, FromSeq: seq, At: at}
		if replaced == nil {
			return nil
		}
		reason := "a new request came first"
		if replaced.Trigger == "request" {
			reason = "replaced by a newer request"
		}
		return []Passed{{Trigger: replaced.Trigger, Text: replaced.Text, At: replaced.At, Seq: replaced.Seq,
			FromSeq: replaced.FromSeq, Reason: reason}}
	case "say":
		line = "agent said: " + clip(st.Text, 1500)
		s.BatchReady = s.BatchReady || pyfmt.Len(st.Text) >= 60
	case "tool":
		s.setTool(st.ID, st.Tool, st.Input)
		if len(s.tools) > OpenToolCalls {
			s.tools = slices.Clone(s.tools[len(s.tools)-OpenToolCalls:])
		}
		line = fmt.Sprintf("agent called %s: %s", st.Tool, clip(argsJSON(st.Input), ActionCap))
		s.BatchActions++
	default:
		tool, in := s.popTool(st.ID)
		named := fileTheRequestNames(s.Goal, in)
		if named != "" && !st.Error {
			s.RequestFile = addRequestFile(s.RequestFile, named, pyfmt.Slice(st.Text, 0, RequestFileCap))
		}
		if isOwnNote(s, st.Text) {
			s.remember("the agent was given the watcher's note")
			return nil
		}
		if !st.Error {
			return nil
		}
		if tool == "" {
			tool = "a tool"
		}
		n := pyfmt.Len(st.Text)
		line = tool + " failed: " + pyfmt.Slice(st.Text, max(0, n-300), n)
		s.BatchReady = true
	}
	s.remember(line)
	if s.Pending != nil && s.Pending.Trigger == "work" {
		s.Pending.Text = tail(s.Pending.Text + "\n" + line)
		s.Pending.Seq = seq
		return nil
	}
	if len(s.Batch) == 0 {
		s.BatchFrom = seq
	}
	s.Batch = append(s.Batch, line)
	if s.Pending == nil && (s.BatchReady || s.BatchActions >= ActionsPerCheck) {
		from := s.BatchFrom
		if from == 0 {
			from = seq
		}
		s.Pending = &Pending{Trigger: "work", Text: tail(strings.Join(s.Batch, "\n")), Seq: seq, FromSeq: from, At: at}
		s.Batch, s.BatchActions, s.BatchReady = nil, 0, false
	}
	return nil
}

// TakeMoment is take_moment: the pending moment, removed from the state.
func TakeMoment(s *WatchState) *Moment {
	p := s.Pending
	if p == nil {
		return nil
	}
	s.Pending = nil
	from := p.FromSeq
	if from == 0 {
		from = p.Seq
	}
	return &Moment{Trigger: p.Trigger, Text: p.Text, Recent: slices.Clone(s.Recent), Files: slices.Clone(s.Files),
		Seq: p.Seq, FromSeq: from, SeenAt: p.At}
}

// ReadFiles is read_files: the client's latest list replaces the last one.
func ReadFiles(s *WatchState, files []FileChange) {
	if len(files) > FilesKept {
		files = files[:FilesKept]
	}
	s.Files = files
}

// QuestionFor is question(state).
func QuestionFor(s *WatchState) string {
	if extra := pyfmt.Strip(s.ThoughtQuery); extra != "" {
		return Question + "\n\nAlso: " + extra
	}
	return Question
}

// MomentLabel is moment_label.
func MomentLabel(trigger, text string) string {
	lines := pyfmt.SplitLines(pyfmt.Strip(text), false)
	if trigger == "request" || len(lines) == 0 {
		return pyfmt.Slice(pyfmt.Strip(text), 0, 200)
	}
	pick := lines[len(lines)-1]
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "agent said: ") {
			pick = lines[i]
			break
		}
	}
	return pyfmt.Slice(pick, 0, 200)
}

// MomentSteps is moment_steps.
func MomentSteps(trigger, text string) int {
	if trigger == "request" {
		return 1
	}
	n := 0
	for _, x := range pyfmt.SplitLines(pyfmt.Strip(text), false) {
		if strings.HasPrefix(x, "agent called ") || strings.HasPrefix(x, "agent said: ") || strings.Contains(x, " failed: ") {
			n++
		}
	}
	return n
}

// FilesLine is files_line.
func FilesLine(files []FileChange) string {
	if len(files) > 40 {
		files = files[:40]
	}
	parts := make([]string, len(files))
	for i, f := range files {
		parts[i] = fmt.Sprintf("%s (+%d -%d)", f.Path, f.Added, f.Removed)
	}
	return strings.Join(parts, ", ")
}

// Situation is situation: the moment as reflect's context.
func Situation(goal string, m *Moment, sent, setAside []string, requestFile string, earlierGoals []string) string {
	parts := []string{"MY REQUEST:\n" + pyfmt.Slice(goal, 0, 3000)}
	if m.Trigger != "request" && pyfmt.Strip(m.Text) != "" {
		lines := pyfmt.SplitLines(pyfmt.Strip(m.Text), false)
		parts = append([]string{"MY LATEST STEP:\n" + lines[len(lines)-1]}, parts...)
	}
	if m.Trigger != "request" {
		if len(earlierGoals) > 0 {
			parts = append([]string{"EARLIER IN THIS SESSION I ASKED (still part of my request):\n" + strings.Join(earlierGoals, "\n")}, parts...)
		}
		parts = append(parts, "WHAT I DID SINCE THE LAST CHECK:\n"+m.Text)
		if len(m.Recent) > 0 {
			parts = append(parts, "MY RECENT STEPS:\n"+strings.Join(lastN(m.Recent, 8), "\n"))
		}
		if len(m.Files) > 0 {
			parts = append(parts, "FILES I CHANGED SO FAR: "+FilesLine(m.Files))
		}
	}
	if requestFile != "" {
		parts = append(parts, "THE FILE MY REQUEST POINTS TO (its rules are part of my request and are current: where memory "+
			"says otherwise, the file wins and memory is out of date):\n"+requestFile)
	}
	if len(sent) > 0 {
		parts = append(parts, "ALREADY TOLD ME:\n"+strings.Join(sent, "\n"))
	}
	if len(setAside) > 0 {
		parts = append(parts, "I SET THESE ASIDE OR ALREADY DID THEM (never raise them again):\n"+strings.Join(setAside, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

// MomentKey is moment_key: the same situation is never judged twice.
func MomentKey(m *Moment) string {
	s, _ := pyjson.Dumps([]any{m.Trigger, pyfmt.Strip(m.Text)}, pyjson.Options{EnsureASCII: true})
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// SkipReason is skip_reason: why the moment is not worth a check, or "" (then it is judged).
func SkipReason(s *WatchState, m *Moment) string {
	if m.Trigger == "request" {
		cleaned := slashOrURL.Sub(m.Text, 0, func(*pyre.Match) string { return " " })
		if len(workWord.FindIter(cleaned, 0, -1)) < MinRequestWords {
			return "request names no work"
		}
	}
	if pyfmt.Strip(m.Text) == "" {
		return "nothing to judge"
	}
	key := MomentKey(m)
	if slices.Contains(s.Judged, key) {
		return "already judged"
	}
	s.Judged = lastN(append(s.Judged, key), JudgedKeys)
	return ""
}

// StripRefs is strip_refs: memory ids cut from a thought.
func StripRefs(text string) string {
	empty := func(*pyre.Match) string { return "" }
	text = uuidsRE.Sub(refIDRE.Sub(text, 0, empty), 0, empty)
	text = danglingRef.Sub(text, 0, func(*pyre.Match) string { return ")" })
	text = spaceBefore.Sub(emptyParens.Sub(text, 0, empty), 0, func(m *pyre.Match) string { g, _ := m.Group(1); return g })
	return pyfmt.Strip(text)
}

// SaysNoProblem is says_no_problem.
func SaysNoProblem(text string) bool { return noProblemRE.Search(text, 0) != nil }

// RetellsInstructions is retells_instructions.
func RetellsInstructions(text string) bool {
	return instructionFileRE.Search(text, 0) != nil && conflictRE.Search(text, 0) == nil
}

// Words is words(s).
func Words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range findAll(wordsRE, pyfmt.Lower(s)) {
		out[w] = true
	}
	return out
}

func shared(a, b map[string]bool) int {
	n := 0
	for w := range a {
		if b[w] {
			n++
		}
	}
	return n
}

// Rewords is rewords: most of the thought's words are in one earlier thought.
func Rewords(text string, earlier []string, share float64) bool {
	w := Words(text)
	if len(w) == 0 {
		return false
	}
	for _, e := range earlier {
		if float64(shared(w, Words(e)))/float64(len(w)) >= share {
			return true
		}
	}
	return false
}

// IsRepeat is is_repeat; "" when the thought is not a repeat.
func IsRepeat(s *WatchState, text string, memoryIDs, setAside, recent []string, stuck bool, spent []string) string {
	if slices.Contains(s.Sent, pyfmt.Strip(text)) {
		return "same_words"
	}
	if len(memoryIDs) > 0 {
		all := true
		for _, id := range memoryIDs {
			if !slices.Contains(s.SentMemories, id) {
				all = false
				break
			}
		}
		if all && !(stuck && !Rewords(text, s.Sent, SameClaim)) {
			return "same_memories"
		}
	}
	if len(setAside) > 0 && Rewords(text, setAside, SameClaim) {
		return "set_aside"
	}
	if len(spent) > 0 && Rewords(text, spent, SpentClaim) {
		return "set_aside"
	}
	if len(recent) > 0 {
		n := 0
		for _, e := range recent {
			if Rewords(text, []string{e}, SameClaim) {
				n++
			}
		}
		if n > RecentReminders {
			return "recent"
		}
	}
	return ""
}

// RecordNote is record_note.
func RecordNote(s *WatchState, text string, memoryIDs []string) {
	s.Sent = lastN(append(s.Sent, pyfmt.Strip(text)), SentKept)
	for _, id := range memoryIDs {
		if !slices.Contains(s.SentMemories, id) {
			s.SentMemories = append(s.SentMemories, id)
		}
	}
	s.SentMemories = lastN(s.SentMemories, SentMemoriesKept)
}

func pyStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return "None"
	}
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		return ""
	}
	return s
}

// Readable is readable: a chat stored as JSON lines (or one JSON array) as its messages' words.
func Readable(text string) string {
	if whole, err := pyjson.LoadsString(text); err == nil {
		if l, ok := whole.([]any); ok {
			parts := make([]string, len(l))
			for i, m := range l {
				if d, ok := m.(*pyjson.OrderedMap); ok {
					c, has := d.Get("content")
					if !has {
						c = ""
					}
					parts[i] = pyStr(c)
				} else {
					parts[i] = pyStr(m)
				}
			}
			return strings.Join(parts, "\n")
		}
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		msg, err := pyjson.LoadsString(line)
		if err != nil {
			out = append(out, line)
			continue
		}
		if d, ok := msg.(*pyjson.OrderedMap); ok {
			c, has := d.Get("content")
			if !has {
				c = ""
			}
			out = append(out, pyStr(c))
		} else {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// QuoteScore is quote_score; ok false when the sentence shares no word with the note.
func QuoteScore(sentence, like string) (float64, bool) {
	want := Words(like)
	sh, foreign := 0, 0
	for w := range Words(sentence) {
		if want[w] {
			sh++
		} else if r := []rune(w); pyre.IsDigit(r[0]) {
			foreign++
		}
	}
	if sh == 0 {
		return 0, false
	}
	return float64(sh - 2*foreign), true
}

// BestSentence is best_sentence: the source sentence that backs the note best, verbatim.
func BestSentence(text, like string, seen map[string]bool) string {
	best, bestScore, have := "", 0.0, false
	rs := []rune(text)
	ms := sentenceCut.FindIterRunes(rs, 0, -1)
	var pieces []string
	last := 0
	for _, m := range ms {
		pieces = append(pieces, string(rs[last:m.Start]))
		last = m.End
	}
	pieces = append(pieces, string(rs[last:]))
	for _, p := range pieces {
		s := pyfmt.Strip(p)
		if n := pyfmt.Len(s); n < 20 || n > 300 {
			continue
		}
		ws := Words(s)
		if len(seen) > 0 && float64(shared(ws, seen)) >= 0.8*float64(len(ws)) {
			continue
		}
		if score, ok := QuoteScore(s, like); ok && (!have || score >= bestScore) {
			best, bestScore, have = s, score, true
		}
	}
	return best
}

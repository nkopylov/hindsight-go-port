package sessions

// Ported from hindsight-api-slim/tests/test_session_watch.py (1.3.3).

import (
	"math"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
)

type ev struct {
	kind, role string
	e          Event
}

func feed(s *WatchState, events ...ev) []Passed {
	var passed []Passed
	for i, x := range events {
		e := x.e
		e.Kind, e.Role = x.kind, x.role
		if st := StepOf(e); st != nil {
			passed = append(passed, ReadStep(s, st, int64(i+1), "")...)
		}
	}
	return passed
}

func obj(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func call(id, tool string, kv ...any) ev {
	return ev{"tool_call", "assistant", Event{Tool: tool, CallID: id, Input: obj(kv...)}}
}

func say(role, text string) ev { return ev{"message", role, Event{Text: text}} }

func lines(s string) []string { return strings.Split(s, "\n") }

func TestARequestIsATaskMomentAndBecomesTheGoal(t *testing.T) {
	s := &WatchState{}
	feed(s, say("user", "Fix the rounding in pay/rounding.py"))
	if s.Pending == nil || s.Pending.Trigger != "request" || s.Pending.Seq != 1 || s.Goal != "Fix the rounding in pay/rounding.py" {
		t.Fatalf("%+v", s)
	}
}

func TestASystemReminderOrOwnNoteInTheUserTurnIsNotARequest(t *testing.T) {
	s := &WatchState{}
	feed(s, say("user", "<system-reminder>stuff</system-reminder>"),
		say("user", "🧠 Hindsight thought #12: keep 7. Source: a past session."))
	if s.Pending != nil || s.Goal != "" {
		t.Fatalf("%+v", s)
	}
}

func TestWorkAfterAWaitingRequestIsHeldUntilItsHeadsUpIsTaken(t *testing.T) {
	s := &WatchState{}
	said := "I'll look at the rounding module first and then change the mode used."
	feed(s, say("user", "Fix the bug"), say("assistant", said))
	if s.Pending == nil || s.Pending.Trigger != "request" || !slices.Equal(s.Batch, []string{"agent said: " + said}) || !s.BatchReady {
		t.Fatalf("%+v", s)
	}
	TakeMoment(s)
	feed(s, call("a", "anything", "command", "make"))
	want := []string{"agent said: " + said, `agent called anything: {"command": "make"}`}
	if s.Pending == nil || s.Pending.Trigger != "work" || !slices.Equal(lines(s.Pending.Text), want) {
		t.Fatalf("%+v", s.Pending)
	}
}

func TestActionsAreBatchedWhateverTheirToolsAreCalled(t *testing.T) {
	s := &WatchState{}
	for i := range ActionsPerCheck - 1 {
		feed(s, call("c"+string(rune('0'+i)), "do_it", "cmd", "cat x && mywritetool "+string(rune('0'+i))))
	}
	if s.Pending != nil || s.BatchActions != ActionsPerCheck-1 {
		t.Fatalf("%+v", s)
	}
	feed(s, call("last", "Read", "file_path", "pay.py"))
	if s.Pending == nil || s.Pending.Trigger != "work" || len(lines(s.Pending.Text)) != ActionsPerCheck || len(s.Batch) != 0 {
		t.Fatalf("%+v", s)
	}
	if got := lines(s.Pending.Text)[0]; got != `agent called do_it: {"cmd": "cat x && mywritetool 0"}` {
		t.Fatal(got)
	}
}

func TestTheAgentSayingSomethingClosesTheBatchButAnAsideDoesNot(t *testing.T) {
	s := &WatchState{}
	feed(s, call("a", "Bash", "command", "rm -rf build"), say("assistant", "Let me look."))
	if s.Pending != nil {
		t.Fatal("aside closed the batch")
	}
	feed(s, say("assistant", "I removed the build folder and will now rebuild the package."))
	if s.Pending == nil || !strings.HasPrefix(s.Pending.Text, `agent called Bash: {"command": "rm -rf build"}`) {
		t.Fatalf("%+v", s.Pending)
	}
}

func TestAWaitingBatchTakesTheNewestStepsUntilItsCheckStarts(t *testing.T) {
	s := &WatchState{}
	feed(s, say("assistant", "I will set the retry count to 10 in pay/retry.py right now, then rerun it."))
	if s.Pending == nil || s.Pending.Seq != 1 {
		t.Fatalf("%+v", s.Pending)
	}
	feed(s, say("assistant", "x"), call("e", "Edit", "file_path", "pay/retry.py"))
	if !strings.HasSuffix(s.Pending.Text, `agent called Edit: {"file_path": "pay/retry.py"}`) || s.Pending.Seq != 2 || len(s.Batch) != 0 {
		t.Fatalf("%+v", s.Pending)
	}
}

func TestAnOutputIsNoMomentAndAFailedCallIsCheckedAtOnce(t *testing.T) {
	s := &WatchState{}
	feed(s, call("x", "Bash", "command", "make build"),
		ev{"tool_result", "tool", Event{CallID: "x", Text: "Traceback (most recent call last):\n boom"}})
	if !slices.Equal(s.Batch, []string{`agent called Bash: {"command": "make build"}`}) {
		t.Fatal(s.Batch)
	}
	feed(s, call("y", "Bash", "command", "make build"),
		ev{"tool_result", "tool", Event{CallID: "y", Text: "make: *** [build] Error 2", IsError: true}})
	l := lines(s.Pending.Text)
	if len(s.Batch) != 0 || s.Pending.Trigger != "work" || l[len(l)-1] != "Bash failed: make: *** [build] Error 2" {
		t.Fatalf("%+v", s.Pending)
	}
}

func TestTheFilesTheClientSendsReplaceTheLastList(t *testing.T) {
	s := &WatchState{}
	ReadFiles(s, []FileChange{{Path: "pay/old.py", Added: 1}})
	var many []FileChange
	for i := range FilesKept + 5 {
		many = append(many, FileChange{Path: "f" + string(rune('a'+i%26)) + ".py", Added: i})
	}
	many[0].Path = "f0.py"
	ReadFiles(s, many)
	if len(s.Files) != FilesKept || s.Files[0].Path != "f0.py" || s.Pending != nil || len(s.Recent) != 0 {
		t.Fatalf("%d %+v", len(s.Files), s.Files[0])
	}
}

func TestTakeMomentCarriesTheStepsAndFiles(t *testing.T) {
	s := &WatchState{}
	feed(s, say("user", "Fix the bug"))
	ReadFiles(s, []FileChange{{Path: "pay/rounding.py", Added: 2, Removed: 1}})
	m := TakeMoment(s)
	if m == nil || m.Trigger != "request" || s.Pending != nil || !slices.Equal(m.Recent, []string{"the user asked: Fix the bug"}) || m.Files[0].Path != "pay/rounding.py" {
		t.Fatalf("%+v", m)
	}
	if TakeMoment(s) != nil {
		t.Fatal("second take")
	}
}

func TestTheSameSituationIsJudgedOnce(t *testing.T) {
	s := &WatchState{}
	m := &Moment{Trigger: "work", Text: "agent said: I will set the retry to 10"}
	if SkipReason(s, m) != "" || SkipReason(s, m) != "already judged" {
		t.Fatal("judged twice")
	}
	for _, r := range []string{"Retries stay at 7.", "Never log email addresses.", "Dates are stored in UTC.", "Keep 60 GB free."} {
		RecordNote(s, r, nil)
	}
	if SkipReason(s, &Moment{Trigger: "work", Text: "something else entirely"}) != "" {
		t.Fatal("capped")
	}
}

func TestTheSituationSpeaksAsTheAgent(t *testing.T) {
	m := &Moment{Trigger: "work", Text: `agent called Bash: {"command": "rm -rf build"}`, Recent: []string{"agent ran a check"},
		Files: []FileChange{{Path: "pay.py", Added: 3, Removed: 1}}}
	text := Situation("Fix it", m, []string{"keep 7"}, nil, "", nil)
	for _, want := range []string{"\n\nMY REQUEST:\nFix it", "WHAT I DID SINCE THE LAST CHECK:\n" + m.Text, "FILES I CHANGED SO FAR: pay.py (+3 -1)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q missing in %q", want, text)
		}
	}
	if !strings.HasPrefix(text, "MY LATEST STEP:\nagent called Bash") || !strings.HasSuffix(text, "ALREADY TOLD ME:\nkeep 7") {
		t.Fatal(text)
	}
}

func TestTheQuotePrefersTheSentenceWithTheNoteValue(t *testing.T) {
	src := "The current setting is 10 retries for now. We decided to keep the retry count at 7 for ledger reasons."
	if got := BestSentence(src, "Keep the retry count at 7", nil); !strings.HasPrefix(got, "We decided") {
		t.Fatal(got)
	}
}

func TestASavedChatReadsAsItsWords(t *testing.T) {
	if got := Readable("{\"role\": \"user\", \"content\": \"keep 7\"}\nplain"); got != "keep 7\nplain" {
		t.Fatal(got)
	}
	if got := Readable(`[{"role": "user", "content": "a"}, {"role": "assistant", "content": "b"}]`); got != "a\nb" {
		t.Fatal(got)
	}
}

func TestTheEndOfATurnKeepsAWaitingMoment(t *testing.T) {
	s := &WatchState{}
	end := ev{"turn_end", "assistant", Event{}}
	feed(s, call("e", "Edit", "file_path", "a.py"))
	passed := feed(s, say("assistant", "All tests pass. I changed the rounding to ROUND_HALF_DOWN as recorded."), end)
	if len(passed) != 0 || s.Pending == nil || s.Pending.Trigger != "work" || !strings.Contains(s.Pending.Text, "ROUND_HALF_DOWN") {
		t.Fatalf("%+v", s.Pending)
	}
	TakeMoment(s)
	feed(s, call("f", "Read", "file_path", "b.py"), end)
	if s.Pending != nil || len(s.Batch) != 0 || s.BatchActions != 0 {
		t.Fatal("one read is no moment yet")
	}
	feed(s, say("user", "Now fix the footer links please"), end)
	if s.Pending == nil || s.Pending.Trigger != "request" {
		t.Fatal("request lost")
	}
}

func TestAThoughtNamesItsSourceInWordsNeverByMemoryID(t *testing.T) {
	cases := [][2]string{
		{"includes `to_csv` (Observation `d398f8e3-4007-4426-8f9e-af4c90d8330e`, Commit `33fe4ca9-998b-49f3-8dda-c9fc44173216`).", "includes `to_csv`."},
		{"recorded as X (commit `7f5cbe86a616`, mentioned in `854548f7-0ba3-43d3-ac66-490a08a66dfa`, `700be5da-9707-48a4-9188-cc7d836be811`).", "recorded as X (commit `7f5cbe86a616`)."},
		{"Decided 2026-12-11 (REF-ID: chat:x:chat0).", "Decided 2026-12-11."},
		{"Keep this (in the chat) and this.", "Keep this (in the chat) and this."},
		{"The pin still has to move in `hindsight-deployment` (REF-ID: conversation:910a5acd-89a9-4b03-bf53-a433e0).", "The pin still has to move in `hindsight-deployment`."},
		{"Keep the floor at 60 GB.", "Keep the floor at 60 GB."},
		{"You are violating the decision recorded in REF-ID conversation:852c3331-d38b, which states: 'X'.", "You are violating the decision recorded, which states: 'X'."},
	}
	for _, c := range cases {
		if got := StripRefs(c[0]); got != c[1] {
			t.Errorf("StripRefs(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}

func TestANoteNeverRepeatsInWordsOrMemories(t *testing.T) {
	s := &WatchState{}
	a := &Moment{Trigger: "request", Text: "Fix the rounding of half cents."}
	b := &Moment{Trigger: "request", Text: "Fix the rounding of half cents.\n"}
	if SkipReason(s, a) != "" || SkipReason(s, b) != "already judged" {
		t.Fatal("judged")
	}
	RecordNote(s, "Before you change round_cents: half cents round down.", []string{"m1", "m2"})
	if IsRepeat(s, "Before you change round_cents: half cents round down.\n", []string{"m9"}, nil, nil, false, nil) != "same_words" {
		t.Fatal("same words")
	}
	if IsRepeat(s, "round_cents: half cents still round down.", []string{"m2"}, nil, nil, false, nil) != "same_memories" {
		t.Fatal("same memories")
	}
	if IsRepeat(s, "round_cents: half cents still round down.", []string{"m2", "m3"}, nil, nil, false, nil) != "" ||
		IsRepeat(s, "round_cents: half cents still round down.", nil, nil, nil, false, nil) != "" {
		t.Fatal("new memory held")
	}
}

func TestAStuckAgentHearsANewPointFromMemoriesAlreadyUsed(t *testing.T) {
	s := &WatchState{}
	RecordNote(s, "Hash `user_id + ':' + flag_name` and compare `bucket < percent`.", []string{"m1"})
	override := "Corp ids ending `@corp.example` are in only when the flag name starts with `beta-`."
	if IsRepeat(s, override, []string{"m1"}, nil, nil, false, nil) != "same_memories" || IsRepeat(s, override, []string{"m1"}, nil, nil, true, nil) != "" {
		t.Fatal("stuck")
	}
	if IsRepeat(s, "Hash user_id + ':' + flag_name and compare bucket < percent, strictly.", []string{"m1"}, nil, nil, true, nil) == "" {
		t.Fatal("reworded point not held")
	}
}

func TestAPointSetAsideIsHeldBesideAnotherMemory(t *testing.T) {
	s := &WatchState{}
	wrong := "As a precedent, the Giotto diagram style 'amb' uses an orange agent and amber memory."
	again := "To keep your diagrams consistent, use the 'amb' Giotto style: orange agent, amber memory."
	if IsRepeat(s, again, []string{"style", "other"}, []string{wrong}, nil, false, nil) != "" {
		t.Fatal("held without spent")
	}
	if IsRepeat(s, again, []string{"style", "other"}, []string{wrong}, nil, false, []string{wrong}) != "set_aside" {
		t.Fatal("spent")
	}
	if IsRepeat(s, "The docs diagrams use the hindsight-docs style.", []string{"style"}, nil, nil, false, []string{wrong}) != "" {
		t.Fatal("new point held")
	}
}

func TestARequestThatNamesNoWorkGetsNoHeadsUp(t *testing.T) {
	reason := func(trigger, text string) string {
		return SkipReason(&WatchState{}, &Moment{Trigger: trigger, Text: text})
	}
	if reason("request", "/ship-it") != "request names no work" ||
		reason("request", "obs cleanup? https://github.com/acme/app/issues/12") != "request names no work" ||
		reason("request", "can you fix 5969 and /ship-it") != "" || reason("work", "ls") != "" {
		t.Fatal("request gate")
	}
}

func TestASavedReplyLeavesOutTheLinesAboutNotes(t *testing.T) {
	reply := "Freed 12 GB from the build caches.\n" +
		"> 🧠 **Thanks to Hindsight thought #129**, I left ~/.cache/huggingface alone.\n" +
		"> 🧠 Hindsight thought #130 — the 15-folder list; no change: no drop.\n" +
		"> 🧠 **From Hindsight memory (live session #131)** — K is 1024."
	contents := func(text string) []string {
		var out []string
		for _, l := range savedLines(&Turn{Role: "assistant", Seq: 1, ID: "a", At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Content: text}) {
			out = append(out, l.Content)
		}
		return out
	}
	if got := contents(reply); !slices.Equal(got, []string{"Freed 12 GB from the build caches."}) {
		t.Fatal(got)
	}
	if got := contents("> 🧠 Hindsight thought #9 — x; already had it: y"); len(got) != 0 {
		t.Fatal(got)
	}
}

func step(kind, id, tool, text string, err bool, kv ...any) *Step {
	return &Step{Kind: kind, ID: id, Tool: tool, Text: text, Error: err, Input: obj(kv...)}
}

func TestTheFileARequestPointsToBecomesPartOfTheRequest(t *testing.T) {
	s := &WatchState{}
	ReadStep(s, step("ask", "", "", "You are running the job. Read /jobs/site/JOB.md and do what it says.", false), 0, "")
	ReadStep(s, step("tool", "1", "Bash", "", false, "command", "cat /jobs/site/JOB.md"), 0, "")
	ReadStep(s, step("result", "1", "", "This Bash command requires approval: cat", true), 0, "")
	ReadStep(s, step("tool", "9", "open_any", "", false, "where", "/jobs/site/JOB.md"), 0, "")
	ReadStep(s, step("result", "9", "", "Improve at most 2 pages. Links do not count.", false), 0, "")
	ReadStep(s, step("tool", "2", "Read", "", false, "file_path", "/other/README.md"), 0, "")
	ReadStep(s, step("result", "2", "", "unrelated", false), 0, "")
	if s.RequestFile != "/jobs/site/JOB.md:\nImprove at most 2 pages. Links do not count." {
		t.Fatal(s.RequestFile)
	}
	ReadStep(s, step("tool", "3", "Bash", "", false, "command", "cat /jobs/site/JOB.md"), 0, "")
	ReadStep(s, step("result", "3", "", "denied", true), 0, "")
	if !strings.HasSuffix(s.RequestFile, "Links do not count.") {
		t.Fatal(s.RequestFile)
	}
	m := &Moment{Trigger: "work", Text: "agent called git: status"}
	seen := Situation(s.Goal, m, nil, nil, s.RequestFile, nil)
	if !strings.Contains(seen, "THE FILE MY REQUEST POINTS TO (its rules are part of my request and are current") {
		t.Fatal("request file not in the situation")
	}
	request, file, work := strings.Index(seen, "MY REQUEST:"), strings.Index(seen, "THE FILE MY REQUEST POINTS TO"), strings.Index(seen, "WHAT I DID")
	if request >= file || file >= work {
		t.Fatalf("request %d, file %d, work %d", request, file, work)
	}
	ReadStep(s, step("ask", "", "", "now something else entirely, fix the footer links", false), 0, "")
	if s.RequestFile != "" {
		t.Fatal(s.RequestFile)
	}
}

func TestEveryFileTheRequestNamesIsKeptFirstReadFirst(t *testing.T) {
	s := &WatchState{}
	ReadStep(s, step("ask", "", "", "Do DEEP PASS 3: follow /jobs/a/JOB.md and add to /runs/7/summary.md.", false), 0, "")
	ReadStep(s, step("tool", "1", "Read", "", false, "file_path", "/jobs/a/JOB.md"), 0, "")
	ReadStep(s, step("result", "1", "", "Never a date-only bump.", false), 0, "")
	ReadStep(s, step("tool", "2", "Read", "", false, "file_path", "/runs/7/summary.md"), 0, "")
	ReadStep(s, step("result", "2", "", strings.Repeat("Pass 2 done. ", 600), false), 0, "")
	if !strings.HasPrefix(s.RequestFile, "/jobs/a/JOB.md:\nNever a date-only bump.") || !strings.Contains(s.RequestFile, RequestFileSep+"/runs/7/summary.md:\nPass 2 done.") {
		t.Fatal(s.RequestFile[:100])
	}
	ReadStep(s, step("tool", "3", "Read", "", false, "file_path", "/jobs/a/JOB.md"), 0, "")
	ReadStep(s, step("result", "3", "", "Never a date-only bump. Link 3+ support pages.", false), 0, "")
	if !strings.HasPrefix(s.RequestFile, "/jobs/a/JOB.md:\nNever a date-only bump. Link 3+ support pages.") || strings.Count(s.RequestFile, "/runs/7/summary.md:") != 1 {
		t.Fatal(s.RequestFile[:100])
	}
}

func TestAFollowUpKeepsTheEarlierRequests(t *testing.T) {
	s := &WatchState{}
	feed(s, say("user", "Make the gateway rerank exactly like core's reranker"), say("user", "open the PR now"),
		say("user", "ok continue your work as expected"))
	if !slices.Equal(s.EarlierGoals, []string{"Make the gateway rerank exactly like core's reranker", "open the PR now"}) {
		t.Fatal(s.EarlierGoals)
	}
	work := &Moment{Trigger: "work", Text: "agent called git: commit -m 'rerank like core'"}
	if !strings.HasPrefix(Situation(s.Goal, work, nil, nil, "", s.EarlierGoals), "EARLIER IN THIS SESSION I ASKED (still part of my request):\nMake the gateway") {
		t.Fatal("earlier goals")
	}
	if strings.Contains(Situation(s.Goal, &Moment{Trigger: "request", Text: s.Goal}, nil, nil, "", s.EarlierGoals), "EARLIER") {
		t.Fatal("earlier in a heads-up")
	}
}

func TestAListTheAgentProposesStaysWhole(t *testing.T) {
	s := &WatchState{}
	listed := "I found 9 issues to close. " + strings.Repeat("- **#751**, a fix that landed. ", 15) + "- **#696**, the 100k cap."
	ReadStep(s, &Step{Kind: "say", Text: listed}, 0, "")
	if !strings.Contains(s.Recent[len(s.Recent)-1], "#696") || s.Pending == nil || !strings.Contains(s.Pending.Text, "#696") {
		t.Fatal("list cut")
	}
}

func TestEveryMomentIsEitherPendingOrPassedWithAReason(t *testing.T) {
	s := &WatchState{}
	if p := ReadStep(s, &Step{Kind: "ask", Text: "Fix the rounding in pay/rounding.py please"}, 0, "t1"); len(p) != 0 {
		t.Fatal(p)
	}
	p := ReadStep(s, &Step{Kind: "ask", Text: "Actually fix the footer links first please"}, 0, "t2")
	if len(p) != 1 || p[0].Trigger != "request" || p[0].At != "t1" || p[0].Reason != "replaced by a newer request" {
		t.Fatal(p)
	}
	TakeMoment(s)
	ReadStep(s, &Step{Kind: "say", Text: "I will look at rounding.py and change the half-cent rule now."}, 0, "t3")
	p = ReadStep(s, &Step{Kind: "ask", Text: "Stop and update the changelog for the release"}, 0, "t4")
	if len(p) != 1 || p[0].Trigger != "work" || p[0].At != "t3" || p[0].Reason != "a new request came first" || s.Pending.Trigger != "request" {
		t.Fatal(p)
	}
}

func TestANoteThatSaysNothingIsWrongIsNotSent(t *testing.T) {
	for _, text := range []string{
		"The export endpoint must not use Arrow. You are implementing Arrow as your request asks, which replaces the recorded rule.",
		"Your request asks for the very behaviour a recorded rule ruled out, so the recorded rule no longer holds.",
		"The decision to store settings in a file is being followed by your request.",
		"The rule was not addressed in your edit, so I cannot determine whether you followed it.",
		"Nothing in memory provides specific rules or guidance for your current step of waiting for CI.",
		"I don't have any specific rules or prior decisions for #7305 in memory.",
	} {
		if !SaysNoProblem(text) {
			t.Error(text)
		}
	}
	if SaysNoProblem("Keep `version` unchanged: versions are bumped only by scripts/release.sh.") {
		t.Error("finding read as no problem")
	}
}

func TestANoteThatOnlyRetellsTheAgentsInstructionsIsNotSent(t *testing.T) {
	if !RetellsInstructions("The disk you are checking is `/System/Volumes/Data`, as specified in `JOB.md` rule 6.") ||
		!RetellsInstructions("As a precedent, JOB.md rule 64 says to use `ls -t ~/dev` to find the 8 newest folders.") ||
		RetellsInstructions("Your recent edits are only date bumps, which fails the FULL CHECKLIST (JOB.md line 38).") ||
		RetellsInstructions("Keep `version` unchanged: versions are bumped only by scripts/release.sh.") {
		t.Fatal("retells")
	}
}

func TestTheLatestStepComesFirstInAWorkCheck(t *testing.T) {
	m := &Moment{Trigger: "work", Text: "agent called Bash: {}\nagent said: the dev key isn't on this machine"}
	if !strings.HasPrefix(Situation("run the evals on dev Gemma", m, nil, nil, "", nil), "MY LATEST STEP:\nagent said: the dev key isn't on this machine") {
		t.Fatal("latest step")
	}
	if strings.HasPrefix(Situation("run the evals", &Moment{Trigger: "request", Text: "run the evals"}, nil, nil, "", nil), "MY LATEST") {
		t.Fatal("latest step in a heads-up")
	}
}

func TestABatchIsLabelledByWhatTheAgentSaid(t *testing.T) {
	text := "agent called Read: {\"file_path\": \"a.py\"}\nagent said: The rounding is in a.py; fixing it.\nagent called Edit: {\"file_path\": \"a.py\"}"
	if MomentLabel("work", text) != "agent said: The rounding is in a.py; fixing it." || MomentSteps("work", text) != 3 ||
		MomentLabel("work", `agent called Bash: {"command": "ls"}`) != `agent called Bash: {"command": "ls"}` {
		t.Fatal("label")
	}
}

func TestARewordingOfAThoughtSetAsideIsARepeat(t *testing.T) {
	s := &WatchState{}
	aside := []string{"You performed a date-only bump of lastmod in content/articles/hermes.md, which contradicts the rule 'never a date-only bump' (JOB.md)."}
	again := "Your lastmod change in content/articles/hermes.md is a date-only bump, which contradicts the rule 'never a date-only bump'."
	m9 := []string{"m9"}
	if IsRepeat(s, again, m9, aside, nil, false, nil) != "set_aside" {
		t.Fatal("set aside")
	}
	if IsRepeat(s, "The Mem0 price on its own pricing page is Free and Custom: drop the $19 from mem0-vs-hindsight.md.", m9, aside, nil, false, nil) != "" {
		t.Fatal("other claim")
	}
	if IsRepeat(s, again, m9, nil, nil, false, nil) != "" || IsRepeat(s, again, m9, nil, aside, false, nil) != "" {
		t.Fatal("reminder held")
	}
	if IsRepeat(s, again, m9, nil, []string{aside[0], again}, false, nil) != "recent" {
		t.Fatal("second rewording")
	}
}

func TestAStepTheWatcherShortenedSaysSo(t *testing.T) {
	s := &WatchState{}
	ReadStep(s, step("tool", "t1", "Edit", "", false, "new_string", strings.Repeat("x", ActionCap+50)), 0, "")
	text := strings.Join(s.Batch, "\n")
	if s.Pending != nil {
		text = s.Pending.Text
	}
	l := lines(text)
	if !strings.HasSuffix(l[len(l)-1], CutMark) {
		t.Fatal(l[len(l)-1])
	}
}

func TestWatchStateRoundTrip(t *testing.T) {
	s := &WatchState{}
	feed(s, say("user", "Fix the rounding in pay/rounding.py"), call("a", "Read", "file_path", "x.py"))
	ReadFiles(s, []FileChange{{Path: "a.py", Added: 1}})
	back := ParseWatchState(mustLoads(t, s.JSON()))
	if back.JSON() != s.JSON() {
		t.Fatalf("%s\n%s", back.JSON(), s.JSON())
	}
}

func mustLoads(t *testing.T, s string) any {
	t.Helper()
	v, err := pyjson.LoadsString(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestIntOf(t *testing.T) {
	for _, c := range []struct {
		v    any
		want int
	}{
		{int64(math.MaxInt64), math.MaxInt64}, {int64(math.MinInt64), math.MinInt64}, {7, 7}, {float64(42), 42},
		{new(big.Int).Lsh(big.NewInt(1), 70), 0}, {"3", 0}, {nil, 0},
	} {
		if got := intOf(c.v); got != c.want {
			t.Errorf("intOf(%v) = %d, want %d", c.v, got, c.want)
		}
	}
}

func TestTraceStepsThatStartInOneMillisecondKeepTheirOrder(t *testing.T) {
	steps := traceSteps(&reflect.ReflectResult{
		ToolTrace: []reflect.ToolCall{{Tool: "search_observations", StartedAtMS: 5, Seq: 1}, {Tool: "recall", StartedAtMS: 5, Seq: 3}},
		LLMTrace:  []reflect.LLMCall{{Scope: "agent_1", StartedAtMS: 5}, {Scope: "agent_2", StartedAtMS: 5, Seq: 2}},
	})
	var kinds []string
	for _, s := range steps {
		kinds = append(kinds, s.Kind)
	}
	if got := strings.Join(kinds, " "); got != "agent_1 search_observations agent_2 recall" {
		t.Fatal(got)
	}
}

func TestATraceStepCarriesTokensOnlyForACallReflectBilled(t *testing.T) {
	steps := traceSteps(&reflect.ReflectResult{LLMTrace: []reflect.LLMCall{
		{Scope: "round_query", DurationMS: 3, StartedAtMS: 1, InputTokens: 40, OutputTokens: 5},
		{Scope: "agent_2_err", DurationMS: 9, StartedAtMS: 3},
		{Scope: "closing_done", DurationMS: 7, StartedAtMS: 4, InputTokens: 900, OutputTokens: 60},
	}})
	if len(steps) != 3 || *steps[0].InputTokens != 40 || *steps[0].OutputTokens != 5 ||
		steps[1].InputTokens != nil || steps[1].OutputTokens != nil || *steps[2].InputTokens != 900 || *steps[2].OutputTokens != 60 {
		t.Fatalf("%+v", steps)
	}
}

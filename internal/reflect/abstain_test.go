package reflect

import (
	"errors"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

func doneWith(answer string, found bool) llm.ToolCall {
	return call("d", "done", "answer", answer, "answer_found", found, "observation_ids", []any{})
}

// abstainRun searches once, then calls d; the closing synthesis echoes d's answer.
func abstainRun(t *testing.T, abstain bool, d llm.ToolCall) (*Result, *scripted, error) {
	t.Helper()
	answer, _ := d.Arguments.Get("answer")
	s := &scripted{turns: []turn{{calls: []llm.ToolCall{obsCall("a")}}, {calls: []llm.ToolCall{d}}}, plain: []any{answer}}
	p := newParams(s, &fakeTools{})
	p.Abstain = abstain
	res, err := Run(t.Context(), p)
	return res, s, err
}

// test_a_done_reporting_nothing_found_returns_empty_instead_of_text
func TestADoneReportingNothingFoundReturnsEmpty(t *testing.T) {
	res, _, err := abstainRun(t, true, doneWith("Nothing conflicts: your change follows the decision.", false))
	if err != nil || !res.Abstained || res.Text != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// test_an_answer_is_returned_as_any_reflect_answer
func TestAnAbstainAnswerIsReturned(t *testing.T) {
	res, _, err := abstainRun(t, true, doneWith("Suffixes are binary: K=1024 (decided in #12).", true))
	if err != nil || res.Abstained || !strings.Contains(res.Text, "K=1024") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// test_an_empty_done_with_abstain_is_silence
func TestAnEmptyDoneWithAbstainIsSilence(t *testing.T) {
	res, _, err := abstainRun(t, true, doneWith("", true))
	if err != nil || !res.Abstained || res.Text != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// test_abstain_tells_the_model_it_may_answer_nothing
func TestAbstainTellsTheModelItMayAnswerNothing(t *testing.T) {
	_, s, _ := abstainRun(t, true, doneWith("x", true))
	if !strings.Contains(s.seen[0].messages[1].Content, "answer nothing") {
		t.Fatalf("first user prompt = %q", s.seen[0].messages[1].Content)
	}
}

// test_an_empty_done_without_abstain_still_fails
func TestAnEmptyDoneWithoutAbstainStillFails(t *testing.T) {
	_, _, err := abstainRun(t, false, doneWith("", true))
	var nae *NoAnswerError
	if !errors.As(err, &nae) {
		t.Fatalf("err = %v, want NoAnswerError", err)
	}
}

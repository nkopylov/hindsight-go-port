package consolidation

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	cprompts "github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Ports of the batch tests of upstream tests/test_consolidation_fact_format.py (1.3.3).

func nov(day int) time.Time { return time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC) }

func launchReply(t *testing.T, newText *string) any {
	t.Helper()
	text := `{"facts": [{"fact_id": "F1", "kind": "lasting", "existing": [{"observation_id": "O1", "effect": "changes"}]}`
	if newText != nil {
		text += `, {"fact_id": "F2", "kind": "lasting", "existing": [{"observation_id": "O1", "effect": "changes", "text": "` + *newText + `"}]}`
	}
	v, err := pyjson.LoadsString(text + "]}")
	if err != nil {
		t.Fatal(err)
	}
	r, err := cprompts.ValidateReply(v)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func launchBatch(t *testing.T, mission string, replies ...any) (*BatchLLMResult, *fakeLLM) {
	t.Helper()
	cfg := dedupConfig(1.0)
	cfg.MaxAttempts = 1
	if mission != "" {
		cfg.Scope.ObservationsMission = &mission
	}
	l := &fakeLLM{content: replies}
	b := &Batcher{LLM: l, Config: cfg}
	pool := []cprompts.Observation{{ID: "o-launch", Text: "The Cedar launch is on 3 December.", Times: cprompts.Times{MentionedAt: nov(20)}}}
	mems := []BatchMemory{
		{ID: "f-old", Text: "The launch was planned for 1 December.", Times: cprompts.Times{MentionedAt: nov(10)}},
		{ID: "f-new", Text: "The launch moved to 10 December.", Times: cprompts.Times{MentionedAt: nov(25)}},
	}
	res, err := b.ConsolidateBatch(context.Background(), mems, pool, nil, nil, -1, map[string][]string{"f-old": {"o-launch"}})
	if err != nil {
		t.Fatal(err)
	}
	return res, l
}

func ptr(s string) *string { return &s }

func TestANewerChangeWithNoTextIsAskedAgain(t *testing.T) {
	res, l := launchBatch(t, "", launchReply(t, ptr("")), launchReply(t, ptr("The Cedar launch is on 10 December.")))
	if res.Failed || len(res.Updates) != 1 || res.Updates[0].Text != "The Cedar launch is on 10 December." ||
		!reflect.DeepEqual(slices.Sorted(slices.Values(res.Updates[0].SourceFactIDs)), []string{"f-new", "f-old"}) {
		t.Fatalf("result %+v", res)
	}
	if len(l.reqs) != 2 || !reflect.DeepEqual(l.reqs[1].Messages[:2], l.reqs[0].Messages) {
		t.Fatalf("calls %d", len(l.reqs))
	}
	complaint := l.reqs[1].Messages[3].Content
	if !strings.Contains(complaint, "fact F2, observation O1: effect is 'changes' but text is empty") || strings.Contains(complaint, "fact F1") {
		t.Fatalf("complaint %q", complaint)
	}
}

func TestANewerChangeLeftBlankTwiceFailsTheBatch(t *testing.T) {
	res, l := launchBatch(t, "", launchReply(t, ptr("")), launchReply(t, ptr("")))
	if !res.Failed || len(l.reqs) != 2 {
		t.Fatalf("failed %v calls %d", res.Failed, len(l.reqs))
	}
}

func TestAnOlderFactLeftBlankIsNotAskedAgain(t *testing.T) {
	res, l := launchBatch(t, "", launchReply(t, nil))
	if len(l.reqs) != 1 || len(res.Updates) != 1 ||
		res.Updates[0].Text != "The Cedar launch is on 3 December. (2026-11-10 00:00: The launch was planned for 1 December.)" {
		t.Fatalf("calls %d result %+v", len(l.reqs), res.Updates)
	}
}

func TestAnOlderFactAddsNoNoteUnderAMission(t *testing.T) {
	res, _ := launchBatch(t, "Leave out earlier plans.", launchReply(t, nil))
	if len(res.Updates) != 1 || res.Updates[0].Text != "The Cedar launch is on 3 December." ||
		!reflect.DeepEqual(res.Updates[0].SourceFactIDs, []string{"f-old"}) || len(res.Creates) != 0 {
		t.Fatalf("result %+v", res)
	}
}

func TestAnEarlierStateNoteIsDatedInTheBankZone(t *testing.T) {
	cfg := dedupConfig(1.0)
	cfg.MaxAttempts = 1
	cfg.DefaultTimezone = "Asia/Tokyo"
	l := &fakeLLM{content: []any{launchReply(t, nil)}}
	b := &Batcher{LLM: l, Config: cfg}
	pool := []cprompts.Observation{{ID: "o-launch", Text: "The Cedar launch is on 3 December.", Times: cprompts.Times{MentionedAt: nov(20)}}}
	mems := []BatchMemory{{ID: "f-old", Text: "The launch was planned for 1 December.", Times: cprompts.Times{MentionedAt: nov(10)}}}
	res, err := b.ConsolidateBatch(context.Background(), mems, pool, nil, nil, -1, nil)
	if err != nil || len(res.Updates) != 1 || !strings.Contains(res.Updates[0].Text, "(2026-11-10 09:00: ") {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestAnEventDateOrASubMinuteGapDoesNotMarkAnObservationLater(t *testing.T) {
	sameMinute := time.Date(2011, 12, 19, 8, 53, 0, 10_000_000, time.UTC)
	checkup := time.Date(2023, 12, 8, 0, 0, 0, 0, time.UTC)
	b, err := cprompts.BuildBatch(cprompts.BatchInput{
		Memories: []cprompts.Memory{
			{ID: "f-mixup", Text: "mix-up", Times: cprompts.Times{MentionedAt: time.Date(2023, 11, 13, 0, 0, 0, 0, time.UTC)}},
			{ID: "f-swing", Text: "swing", Times: cprompts.Times{MentionedAt: sameMinute}},
		},
		Observations: []cprompts.Observation{
			{ID: "o-checkup", Text: "o-checkup", Times: cprompts.Times{OccurredStart: checkup, OccurredEnd: checkup,
				MentionedAt: time.Date(2023, 11, 2, 0, 0, 0, 0, time.UTC)}},
			{ID: "o-swing", Text: "o-swing", Times: cprompts.Times{MentionedAt: sameMinute.Add(20 * time.Millisecond)}},
		},
		RemainingSlots: ptrInt(5), MaxObservations: 10,
		Closest: map[string][]string{"f-mixup": {"o-checkup"}, "f-swing": {"o-swing"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.User, "stated after this fact") || strings.Contains(b.User, "newer_than_input_facts") {
		t.Fatalf("user %q", b.User)
	}
	if b.StatedAfter("f-mixup", "o-checkup") || b.StatedAfter("f-swing", "o-swing") {
		t.Fatal("an event date or a sub-minute gap marked an observation later")
	}
}

func ptrInt(n int) *int { return &n }

package consolidation

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// maxTriageCandidates is how many observations of its recall a fact is compared with.
const maxTriageCandidates = 10

const (
	coversYes  = "Everything `new_fact` says is already in `existing_observations.{key}`, for the same entity, possibly paraphrased."
	coversNo   = "`new_fact` says something `existing_observations.{key}` does not, or is about a different entity."
	covers     = "Does `existing_observations.{key}` already say what `new_fact` says, even in other words?"
	touches    = "Knowing `new_fact`, should `existing_observations.{key}` now be worded differently or more precisely?"
	touchesYes = "`new_fact` makes something in `existing_observations.{key}` out of date or wrong, or tells what a vague " +
		"part of it refers to (who 'he' is, where 'her home country' is, what 'the project' is), so the " +
		"observation should now say it."
	touchesNo = "`existing_observations.{key}` stays right and complete as it is; `new_fact` is about something else, or " +
		"adds only a separate detail."
)

var relationQuestion = decision.Question{Key: "relation", Type: decision.Choice, Instructions: "How does `new_fact` relate to `existing_observations`?",
	Options: []decision.Option{
		{Key: "restates", Description: "Some existing observation already says what `new_fact` says, about the same entity, even if in other " +
			"words: a paraphrase, a synonym, a shorter or vaguer version of it. Storing `new_fact` would add nothing."},
		{Key: "new", Description: "`new_fact` says something no existing observation says: a new entity, or a new attribute of a known " +
			"one. It does not touch anything an observation says: it does not change it, and does not make a vague " +
			"part of it specific."},
		{Key: "changes", Description: "`new_fact` touches what an existing observation says: it changes, corrects, reverses or retires it; " +
			"updates a count, member, status or value in it; makes a vague part of it specific (it names who, " +
			"where or what the observation only hints at, like 'her home country'); or tells an earlier state of it."},
		{Key: "chatter", Description: "`new_fact` is passing chatter (a greeting, thanks, a momentary activity, what is on a screen right now) " +
			"with no lasting knowledge in it."},
	}}

// Triage is what a decision model settled of a batch without the LLM.
type Triage struct {
	// Restates maps a fact to the observation that already says it, in the order of the facts.
	Restates []Restatement
	Chatter  map[string]bool
}

// Restatement is a fact that is only evidence for an observation.
type Restatement struct{ FactID, ObservationID string }

func (t *Triage) settled(factID string) bool {
	for _, r := range t.Restates {
		if r.FactID == factID {
			return true
		}
	}
	return t.Chatter[factID]
}

func dated(text, stated string, start, end, mentioned *time.Time) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("text", text)
	for _, d := range []struct {
		key string
		t   *time.Time
	}{{"occurred_start", start}, {"occurred_end", end}, {stated, mentioned}} {
		if d.t != nil {
			day, _ := pyfmt.Strftime(*d.t, "%Y-%m-%d")
			m.Set(d.key, day)
		}
	}
	return m
}

func yesNo(key, instructions, yes, no, observation string) decision.Question {
	named := strings.NewReplacer("{key}", observation)
	return decision.Question{Key: key + observation, Type: decision.Choice, Instructions: named.Replace(instructions),
		Options: []decision.Option{{Key: "yes", Description: named.Replace(yes)}, {Key: "no", Description: named.Replace(no)}}}
}

func askTriage(ctx context.Context, dm *decision.Model, m Memory, candidates []pipeline.Fact) (*decision.Answers, error) {
	questions := []decision.Question{relationQuestion}
	match := decision.Question{Key: "match", Type: decision.Choice, Instructions: "Which existing observation is about the same entity and attribute as `new_fact`?"}
	observations := pyjson.NewOrderedMap()
	var perObservation []decision.Question
	for i, c := range candidates {
		key := "o" + strconv.Itoa(i)
		match.Options = append(match.Options, decision.Option{Key: key, Description: "`existing_observations." + key + "`"})
		perObservation = append(perObservation, yesNo("covers_", covers, coversYes, coversNo, key), yesNo("touches_", touches, touchesYes, touchesNo, key))
		observations.Set(key, dated(c.Text, "last_stated_on", c.OccurredStart, c.OccurredEnd, c.MentionedAt))
	}
	if len(candidates) > 1 {
		questions = append(questions, match)
	}
	sentence, _, _ := strings.Cut(m.Text, " | ")
	state := pyjson.NewOrderedMap()
	state.Set("new_fact", dated(pyfmt.Strip(sentence), "stated_on", m.OccurredStart, m.OccurredEnd, m.MentionedAt))
	state.Set("existing_observations", observations)
	return dm.Ask(ctx, "decision_consolidation_triage", state, append(questions, perObservation...))
}

func picked(a *decision.Answers, key string) string {
	answer, _ := a.Get(key)
	if k, ok := answer.MostLikely(); ok {
		return k
	}
	if answer.Choice != nil {
		return *answer.Choice
	}
	return ""
}

// triage asks dm of each fact with observations to compare against, in parallel, whether it only restates one of them
// or is chatter. Every other fact, and one whose request fails or whose answers disagree, is left to the LLM. A bank
// with a mission of its own drops no chatter.
func triage(ctx context.Context, dm *decision.Model, memories []Memory, recalls []*pipeline.Result, mission bool) (*Triage, error) {
	started := clock.MonoNow()
	out := &Triage{Chatter: map[string]bool{}}
	answers, errs := make([]*decision.Answers, len(memories)), make([]error, len(memories))
	candidates := func(i int) []pipeline.Fact { return recalls[i].Facts[:min(len(recalls[i].Facts), maxTriageCandidates)] }
	asked := 0
	var wg sync.WaitGroup
	for i, m := range memories {
		if len(recalls[i].Facts) == 0 {
			continue
		}
		asked++
		wg.Go(func() { answers[i], errs[i] = askTriage(ctx, dm, m, candidates(i)) })
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var tokens int64
	for i, m := range memories {
		if errs[i] != nil {
			slog.WarnContext(ctx, "[CONSOLIDATION][triage] request failed, fact goes to the LLM: "+pyerrors.Str(errs[i]))
		}
		if answers[i] == nil {
			continue
		}
		tokens += answers[i].InputTokens
		if err := out.judge(m, candidates(i), answers[i], mission); err != nil {
			return nil, err
		}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION][triage] facts=%d asked=%d restates=%d chatter=%d decision_input_tokens=%d seconds=%.2f",
		len(memories), asked, len(out.Restates), len(out.Chatter), tokens, clock.Since(started).Seconds()))
	return out, nil
}

func (t *Triage) judge(m Memory, candidates []pipeline.Fact, a *decision.Answers, mission bool) error {
	for i, c := range candidates {
		// Older news never rewrites a newer observation.
		newer := c.MentionedAt != nil && m.MentionedAt != nil && c.MentionedAt.After(*m.MentionedAt)
		if picked(a, "touches_o"+strconv.Itoa(i)) == "yes" && !newer {
			return nil
		}
	}
	switch picked(a, "relation") {
	case "chatter":
		if !mission {
			t.Chatter[m.ID] = true
		}
	case "restates":
		target := picked(a, "match")
		if target == "" {
			target = "o0"
		}
		if picked(a, "covers_"+target) != "yes" {
			return nil
		}
		i, err := strconv.Atoi(target[1:])
		if err != nil || i >= len(candidates) {
			return fmt.Errorf("consolidation triage: the decision model matched %q", target)
		}
		t.Restates = append(t.Restates, Restatement{m.ID, candidates[i].ID})
	}
	return nil
}

// addTo writes the restatements as actions: evidence for the observation, whose text stays. One response updates an
// observation once, and evidence for an observation it deleted goes to the one that took it over, if any.
func (t *Triage) addTo(r *BatchLLMResult, textByID map[string]string) {
	for _, s := range t.Restates {
		target, gone := s.ObservationID, false
		for _, d := range r.Deletes {
			if d.ObservationID == s.ObservationID {
				if gone = d.MergedInto == nil; !gone {
					target = *d.MergedInto
				}
			}
		}
		if gone {
			continue
		}
		if u := updateOf(r, target); u != nil {
			u.SourceFactIDs = append(u.SourceFactIDs, s.FactID)
		} else if text, ok := textByID[target]; ok {
			r.Updates = append(r.Updates, &core.UpdateAction{ObservationID: target, Text: text, SourceFactIDs: []string{s.FactID},
				Reason: "triage: restates this observation"})
		}
	}
}

func updateOf(r *BatchLLMResult, observationID string) *core.UpdateAction {
	for _, u := range r.Updates {
		if u.ObservationID == observationID {
			return u
		}
	}
	return nil
}

package reflect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/delta"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const (
	roundRecallMaxTokens    = 8192
	decisionContextMaxChars = 6000
	// An answer can need more facts than a recall shows: a count over seven customers is seven of them.
	pruneShortlist, pruneMinKeep = 25, 15
)

// Decider is a decision model that runs the retrieval: every layer is searched at once, in rounds, and it cuts what a
// round found and says when that is enough.
type Decider interface {
	Rank(ctx context.Context, query string, docs []string, o decision.RankOptions) ([]float64, error)
	Sufficient(ctx context.Context, query, evidence string, pictures []decision.Picture) (bool, error)
}

type evidenceKey struct{ list, id string }

// rounds is the state of a run whose retrieval a decision model runs.
type rounds struct {
	model   Decider
	request string // what evidence is judged against: the query with the start of its context
	failed  bool   // the model failed once: from there on the LLM decides when to stop

	pagesAnswered bool
	landed        bool // the last turn was a round the model has not judged yet
	nothingNew    bool // that round found only what earlier ones had
	start         int  // where its messages begin
	shown         map[evidenceKey]bool
	searchedAgain bool // a follow-up round ran
}

func newRounds(p Params) *rounds {
	request := p.Query
	if pyfmt.Strip(p.Context) != "" {
		request += "\n\n## Context\n" + pyfmt.Slice(p.Context, 0, decisionContextMaxChars)
	}
	return &rounds{model: p.Decision, request: request, shown: map[evidenceKey]bool{}}
}

func (a *agent) decisionCall(scope string, start time.Time) LLMCall {
	ms := clock.Since(start).Milliseconds()
	return LLMCall{Scope: scope, DurationMS: ms, StartedAtMS: a.nowMS() - ms}
}

// sufficient is the model's verdict on evidence; false when it fails, which only costs LLM turns.
func (a *agent) sufficient(ctx context.Context, scope, evidence string, pictures []decision.Picture) (bool, LLMCall, error) {
	start := clock.MonoNow()
	yes, err := a.rounds.model.Sufficient(ctx, a.rounds.request, evidence, pictures)
	call := a.decisionCall(scope, start)
	if err != nil {
		if ctx.Err() != nil {
			return false, call, ctx.Err()
		}
		a.rounds.failed = true
		a.logf(slog.LevelWarn, "Decision-orchestrated: decision model failed, using agent turns: %s", pyerrors.Str(err))
	}
	return yes && err == nil, call, nil
}

// judgeRound asks whether the round that just landed ends the retrieval; if not, followUp is whether the next turn must
// search.
func (a *agent) judgeRound(ctx context.Context) (enough, followUp bool, err error) {
	r := a.rounds
	r.landed = false
	if r.nothingNew {
		a.logf(slog.LevelInfo, "Decision-orchestrated: the follow-up round found nothing new.")
		return true, false, nil
	}
	// The newest round first: the model reads only the start of evidence that outgrows its window.
	var evidence []string
	for i := range a.messages {
		if m := a.messages[(r.start+i)%len(a.messages)]; m.Role == "tool" {
			evidence = append(evidence, m.Content)
		}
	}
	var pictures []decision.Picture
	for _, p := range a.pictures {
		pictures = append(pictures, decision.Picture(p))
	}
	enough, call, err := a.sufficient(ctx, "decision_sufficiency", strings.Join(evidence, "\n\n"), pictures)
	a.traceLLM(call)
	if enough {
		a.logf(slog.LevelInfo, "Decision-orchestrated: the first retrieval answers the question.")
	}
	return enough, !r.searchedAgain && !r.failed, err
}

// firstRound searches every layer with the request rewritten into one search query.
func (a *agent) firstRound(ctx context.Context, forced []string) ([]llm.ToolCall, error) {
	request := a.p.Query
	if pyfmt.Strip(a.p.Context) != "" {
		request += "\n\n## Context\n" + a.p.Context
	}
	query, err := a.tracked(ctx, request, "round_query", reflectp.RoundSearchQuerySystemPrompt, a.deterministicTemperature(), nil, nil)
	if err != nil {
		var limit *LLMCallLimitError
		if cancelled(ctx, err) || errors.As(err, &limit) {
			return nil, err
		}
		a.logf(slog.LevelWarn, "search-query rewrite failed, searching the request as written: %s", err.Error())
	}
	if query = strings.Trim(query, `"`); query == "" {
		query = a.p.Query
	}
	return a.round(forced, query, "round_"), nil
}

// followUp turns the calls of a turn that searches into another round with that search's query, beside its other calls.
func (a *agent) followUp(forced []string, calls []llm.ToolCall, iteration int) ([]llm.ToolCall, bool) {
	isForced := map[string]bool{}
	for _, name := range forced {
		isForced[name] = true
	}
	for _, tc := range calls {
		query := getArg(argsOf(tc.Arguments), "query", nil)
		if !isForced[normalizeToolName(tc.Name)] || !pyval.Truthy(query) {
			continue
		}
		round := a.round(forced, pyStr(query), fmt.Sprintf("round%d_", iteration+1))
		for _, other := range calls {
			if !isForced[normalizeToolName(other.Name)] && !isDoneTool(other.Name) {
				round = append(round, other)
			}
		}
		a.rounds.searchedAgain = true
		return round, true
	}
	return calls, false
}

// processFreeDone takes the done of a free turn as the answer.
func (a *agent) processFreeDone(ctx context.Context, call llm.ToolCall, finishReason string, iterations int) (*Result, error) {
	ctx, span := tracing.Start(ctx, "hindsight.reflect_tool_call")
	defer span.End()
	span.SetStr("hindsight.scope", "reflect_tool_call")
	span.SetStr("hindsight.operation", "reflect_tool_call")
	return a.processClosing(ctx, call, finishReason, iterations)
}

func (a *agent) round(forced []string, query, idPrefix string) []llm.ToolCall {
	calls := make([]llm.ToolCall, len(forced))
	for i, tool := range forced {
		args := object("query", query, "reason", "parallel round")
		if tool == "recall" && a.limits.RecallMaxTokens < roundRecallMaxTokens {
			args.Set("max_tokens", int64(roundRecallMaxTokens))
		}
		calls[i] = llm.ToolCall{ID: idPrefix + tool, Name: tool, Arguments: args}
	}
	return calls
}

// cutRound leaves in a round's results what no earlier round showed and the model finds relevant. Pages that answer the
// request on their own are read alone: the facts behind them are what they already replaced.
func (a *agent) cutRound(ctx context.Context, iteration int, calls []llm.ToolCall, results []toolOutcome) error {
	r := a.rounds
	before := len(r.shown)
	for i, tc := range calls {
		switch normalizeToolName(tc.Name) {
		case "search_mental_models", "search_observations", "recall":
			results[i].output = r.unseen(results[i].output)
		}
	}
	r.nothingNew = iteration > 0 && len(r.shown) == before

	var pages *pyjson.OrderedMap
	if iteration == 0 && pyfmt.Lower(budgetOrLow(a.p.Budget)) != "high" {
		pages = freshUsablePages(calls, results)
	}
	if pages == nil {
		kept, call, err := a.prune(ctx, results)
		a.traceLLM(call)
		copy(results, kept)
		return err
	}
	text, err := pyjson.Dumps(pages, pyjson.Options{EnsureASCII: true, DefaultStr: true})
	if err != nil {
		return err
	}
	var kept []toolOutcome
	var pruning LLMCall
	var pruneErr error
	var wg sync.WaitGroup
	wg.Go(func() { kept, pruning, pruneErr = a.prune(ctx, results) })
	enough, verdict, err := a.sufficient(ctx, "decision_pages_sufficiency", text, nil)
	wg.Wait()
	a.traceLLM(verdict)
	a.traceLLM(pruning)
	if err = errors.Join(err, pruneErr); err != nil {
		return err
	}
	if !enough {
		copy(results, kept)
		return nil
	}
	a.logf(slog.LevelInfo, "Decision-orchestrated: the pages answer; lower layers not shown.")
	r.pagesAnswered = true
	for i, tc := range calls {
		switch normalizeToolName(tc.Name) {
		case "search_observations":
			results[i].output = object("observations", []any{})
		case "recall":
			results[i].output = object("memories", []any{})
		}
	}
	return nil
}

func isError(output *pyjson.OrderedMap) bool {
	_, failed := output.Get("error")
	return failed
}

func copyOf(m *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		out.Set(k, v)
	}
	return out
}

// filterItems is m with the items of its list key that keep accepts; keep gets an item's id, "None" without one.
func filterItems(m *pyjson.OrderedMap, key string, keep func(id string, has bool) bool) {
	v, _ := m.Get(key)
	items, ok := v.([]any)
	if !ok {
		return
	}
	out := []any{}
	for _, item := range items {
		id, has := itemID(item)
		if !has {
			id = "None"
		}
		if keep(id, has) {
			out = append(out, item)
		}
	}
	m.Set(key, out)
}

func filterKeys(m *pyjson.OrderedMap, key string, keep func(id string) bool) {
	v, _ := m.Get(key)
	entries, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return
	}
	out := pyjson.NewOrderedMap()
	for id, e := range entries.All() {
		if keep(id) {
			out.Set(id, e)
		}
	}
	m.Set(key, out)
}

// unseen is a search's result without what an earlier search returned, and remembers the rest.
func (r *rounds) unseen(output *pyjson.OrderedMap) *pyjson.OrderedMap {
	if isError(output) {
		return output
	}
	out := copyOf(output)
	for _, list := range []string{"mental_models", "observations", "memories"} {
		var fresh []string
		filterItems(out, list, func(id string, has bool) bool {
			if r.shown[evidenceKey{list, id}] {
				return false
			}
			if has {
				fresh = append(fresh, id)
			}
			return true
		})
		for _, id := range fresh {
			r.shown[evidenceKey{list, id}] = true
		}
	}
	filterKeys(out, "chunks", func(id string) bool {
		seen := r.shown[evidenceKey{"chunks", id}]
		r.shown[evidenceKey{"chunks", id}] = true
		return !seen
	})
	return out
}

// freshUsablePages is the page search's result with its whole pages when every hit is fresh and has text, else nil.
func freshUsablePages(calls []llm.ToolCall, results []toolOutcome) *pyjson.OrderedMap {
	for i, tc := range calls {
		if normalizeToolName(tc.Name) != "search_mental_models" {
			continue
		}
		models, _ := results[i].output.Get("mental_models")
		if !pyval.Truthy(models) || !allMentalModelsUsableAndFresh(results[i].output) {
			return nil
		}
		out, whole := copyOf(results[i].output), []any{}
		for _, m := range listItems(models) {
			if page, ok := m.(*pyjson.OrderedMap); ok {
				if _, ok := page.Get("content"); ok {
					whole = append(whole, m)
				}
			}
		}
		out.Set("mental_models", whole)
		return out
	}
	return nil
}

// evidenceLine is a fact, an observation or a chunk as the decision model reads it: its dates, then its text.
func (a *agent) evidenceLine(item any, textKey string) string {
	m, ok := item.(*pyjson.OrderedMap)
	if !ok {
		return pyStr(item)
	}
	text := pyStr(getArg(m, textKey, ""))
	f := delta.Fact{}
	f.OccurredStart, _ = m.Get("occurred_start")
	f.OccurredEnd, _ = m.Get("occurred_end")
	f.MentionedAt, _ = m.Get("mentioned_at")
	if dates := delta.FactDates(f, a.p.TZ); dates != "" {
		return "[" + dates + "] " + text
	}
	return text
}

type evidenceSlot struct {
	result int
	evidenceKey
}

// prune drops the observations, facts and chunks the model finds irrelevant, weighed as one pool, and the source facts
// only those cited. Pages stay whole, and so does everything when the model fails.
func (a *agent) prune(ctx context.Context, results []toolOutcome) ([]toolOutcome, LLMCall, error) {
	start := clock.MonoNow()
	var slots []evidenceSlot
	var texts []string
	seen := map[evidenceSlot]bool{}
	add := func(result int, list, id, text string) {
		if slot := (evidenceSlot{result, evidenceKey{list, id}}); !seen[slot] {
			seen[slot] = true
			slots, texts = append(slots, slot), append(texts, text)
		}
	}
	for i, r := range results {
		if isError(r.output) {
			continue
		}
		for _, list := range []string{"observations", "memories"} {
			items, _ := r.output.Get(list)
			for _, item := range listItems(items) {
				if id, ok := itemID(item); ok {
					add(i, list, id, a.evidenceLine(item, "text"))
				}
			}
		}
		v, _ := r.output.Get("chunks")
		if chunks, ok := v.(*pyjson.OrderedMap); ok {
			for id, chunk := range chunks.All() {
				add(i, "chunks", id, a.evidenceLine(chunk, "chunk_text"))
			}
		}
	}
	if len(texts) < 2 {
		return results, a.decisionCall("decision_prune", start), nil
	}
	scores, err := a.rounds.model.Rank(ctx, a.rounds.request, texts, decision.RankOptions{Prune: true, Shortlist: pruneShortlist, MinKeep: pruneMinKeep})
	call := a.decisionCall("decision_prune", start)
	if err != nil {
		if ctx.Err() != nil {
			return nil, call, ctx.Err()
		}
		a.logf(slog.LevelWarn, "Decision-orchestrated: pruning failed, keeping all evidence: %s", pyerrors.Str(err))
		return results, call, nil
	}
	kept := map[evidenceSlot]bool{}
	for i, slot := range slots {
		if scores[i] > 0 {
			kept[slot] = true
		}
	}
	a.logf(slog.LevelInfo, "Decision-orchestrated: kept %d/%d evidence items.", len(kept), len(slots))
	out := make([]toolOutcome, len(results))
	for i, r := range results {
		out[i] = r
		if !isError(r.output) {
			out[i].output = keepSlots(r.output, func(list, id string) bool { return kept[evidenceSlot{i, evidenceKey{list, id}}] })
		}
	}
	return out, call, nil
}

func keepSlots(output *pyjson.OrderedMap, kept func(list, id string) bool) *pyjson.OrderedMap {
	out := copyOf(output)
	for _, list := range []string{"observations", "memories"} {
		filterItems(out, list, func(id string, _ bool) bool { return kept(list, id) })
	}
	filterKeys(out, "chunks", func(id string) bool { return kept("chunks", id) })
	cited := map[string]bool{}
	observations, _ := out.Get("observations")
	for _, o := range listItems(observations) {
		if m, ok := o.(*pyjson.OrderedMap); ok {
			ids, _ := m.Get("source_fact_ids")
			for _, id := range listItems(ids) {
				cited[pyStr(id)] = true
			}
		}
	}
	filterKeys(out, "source_facts", func(id string) bool { return cited[id] })
	return out
}

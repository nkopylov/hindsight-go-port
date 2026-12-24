// Package reflect is the reflect agent: the tool-calling loop that gathers evidence through the
// retrieval tools and the steps that turn it into an answer.
package reflect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/doc"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/present"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const (
	// DefaultMaxIterations is reflect_max_iterations' default.
	DefaultMaxIterations = 10
	// DefaultObservationsToolMaxTokens is search_observations' budget when nothing configures one.
	DefaultObservationsToolMaxTokens = 5000
	// DefaultMentalModelsReadMaxTokens is the budget of one read_mental_models call.
	DefaultMentalModelsReadMaxTokens = 6000

	toolArgMinTokens         = 1000
	toolArgMaxTokens         = 16000
	schemaLoopTurnMaxTokens  = 1024
	maxContextTokensFallback = 100_000
)

var retrievalTools = map[string]bool{
	"search_mental_models": true, "read_mental_models": true, "search_observations": true, "recall": true,
}

// ToolLimits are the budgets a retrieval tool gets when the model names none.
type ToolLimits struct {
	RecallMaxTokens           int
	RecallChunkMaxTokens      int
	ObservationsMaxTokens     int
	MentalModelsReadMaxTokens int
}

// ShippedToolLimits are the tool budgets of a caller that resolves none.
var ShippedToolLimits = ToolLimits{
	RecallMaxTokens: 2048, RecallChunkMaxTokens: 1000,
	ObservationsMaxTokens: DefaultObservationsToolMaxTokens, MentalModelsReadMaxTokens: DefaultMentalModelsReadMaxTokens,
}

// ToolFuncs run the retrieval tools for one reflect. Queries and ids are the model's argument
// values as decoded, not necessarily strings; an error is a tool that raised.
type ToolFuncs struct {
	SearchMentalModels func(ctx context.Context, query any, maxResults int) (*pyjson.OrderedMap, error)
	ReadMentalModels   func(ctx context.Context, ids []any, maxTokens int) (*pyjson.OrderedMap, error)
	SearchObservations func(ctx context.Context, query any, maxTokens int) (*pyjson.OrderedMap, error)
	Recall             func(ctx context.Context, query any, maxTokens, maxChunkTokens int) (*pyjson.OrderedMap, []knowledge.Picture, error)
	Expand             func(ctx context.Context, ids []any) (*pyjson.OrderedMap, error)
}

// Directive is one active directive reflect applies.
type Directive struct {
	ID, Name, Content string
}

// DirectiveInfo is a directive as the result reports it.
type DirectiveInfo struct {
	ID, Name, Content string
}

// ToolCall is one tool call of the trace: the model's call as made and the tool's raw output.
type ToolCall struct {
	Tool        string
	Reason      *string
	Input       *pyjson.OrderedMap
	Output      *pyjson.OrderedMap
	DurationMS  int64
	StartedAtMS int64
	Seq         int // place among the tool and LLM calls of the run: starts can share a millisecond
	Iteration   int
}

// LLMCall is one LLM call of the trace.
type LLMCall struct {
	Scope        string
	DurationMS   int64
	StartedAtMS  int64
	Seq          int // as ToolCall.Seq
	InputTokens  int64
	OutputTokens int64
}

// Result is what a reflect run produced.
type Result struct {
	Text string
	// Document is the answer's structure when done wrote a markdown page.
	Document              *doc.Document
	StructuredOutput      *pyjson.OrderedMap
	StructuredOutputError *string
	Iterations            int
	ToolsCalled           int
	ToolTrace             []ToolCall
	LLMTrace              []LLMCall
	Usage                 llm.TokenUsage
	UsedMemoryIDs         []string
	UsedMentalModelIDs    []string
	UsedObservationIDs    []string
	DirectivesApplied     []DirectiveInfo
	// Abstained is an Abstain run whose retrieval did not answer the request: Text is empty.
	Abstained bool
}

// Params is one reflect run. IncludeObservations, IncludeRecall and StoreDocumentText are
// passed explicitly by every caller; zero values mean "off".
type Params struct {
	LLM                 *llm.Provider
	BankID              string
	Query               string
	Profile             reflectp.BankProfile
	Tools               ToolFuncs
	Context             string
	MaxIterations       int
	MaxTokens           *int
	ResponseSchema      *pyjson.OrderedMap
	Directives          []Directive
	HasMentalModels     bool
	IncludeObservations bool
	IncludeRecall       bool
	Budget              string
	MaxContextTokens    int
	OutputLanguage      string
	StoreDocumentText   bool
	// ObservationsShowSourceFacts is an observation search that attaches its source facts.
	ObservationsShowSourceFacts bool
	AnswerAsDocument            bool
	// Abstain makes an empty answer a valid outcome: a done reporting nothing found, or no answer,
	// returns Abstained instead of failing.
	Abstain bool
	// EvidenceTextOnly shows each retrieved memory as its text and dates only.
	EvidenceTextOnly bool
	// ToolLimits nil uses ShippedToolLimits.
	ToolLimits *ToolLimits
	ReflectID  string
	TZ         *time.Location
	Clock      clock.Clock
	Encoding   *tokenizer.Encoding
	// Temperature is llm_temperature_reflect; nil leaves the parameter out.
	Temperature *float64
	// StrictToolTurns is llm_strict_schema_reflect_tool_turns.
	StrictToolTurns bool
	// StrictStructured is llm_strict_schema_reflect, for the structured-output call.
	StrictStructured bool
	// MaxCompletionTokens is reflect_max_completion_tokens.
	MaxCompletionTokens *int
	// Decision runs the retrieval in rounds; nil leaves every turn to the LLM.
	Decision Decider
	// MaxLLMCalls caps the run's LLM calls: a call past it fails the run with LLMCallLimitError.
	MaxLLMCalls *int
}

// NoAnswerError is a run that ended without an answer.
type NoAnswerError struct{ Msg string }

func (e *NoAnswerError) Error() string   { return e.Msg }
func (e *NoAnswerError) PyClass() string { return "ReflectNoAnswerError" }

// ToolCallError is a run whose model never produced a call the loop could read.
type ToolCallError struct{ Msg string }

func (e *ToolCallError) Error() string   { return e.Msg }
func (e *ToolCallError) PyClass() string { return "ReflectToolCallError" }

// ToolExecutionError is a retrieval tool that raised: the evidence set is incomplete.
type ToolExecutionError struct {
	Msg string
	Err error
}

func (e *ToolExecutionError) Error() string   { return e.Msg }
func (e *ToolExecutionError) Unwrap() error   { return e.Err }
func (e *ToolExecutionError) PyClass() string { return "ReflectToolExecutionError" }

type historyEntry = reflectp.HistoryEntry

type summaryEntry struct {
	tool, inputSummary string
	durationMS         int64
	outputChars        int
}

type agent struct {
	p        Params
	llm      caller
	cap      *callCap
	limits   ToolLimits
	start    time.Time
	tools    []toolschema.Tool
	llmTools []llm.Tool
	loop     []llm.Tool
	enabled  map[string]bool

	messages  []llm.Message
	counts    map[string]int
	presenter *present.Presenter

	directivesApplied []DirectiveInfo
	totalToolsCalled  int
	sawToolCall       bool
	toolTrace         []ToolCall
	toolSummary       []summaryEntry
	llmTrace          []LLMCall
	contextHistory    []historyEntry
	// pictures are all the knowledge-bank pictures the model was shown.
	pictures []knowledge.Picture
	usage    llm.TokenUsage

	availableMemoryIDs      map[string]bool
	availableMentalModelIDs map[string]bool
	availableObservationIDs map[string]bool

	forcingReleased     bool
	forcedStepsDone     int
	emittedWireIDs      map[string]bool
	compacted           bool
	recallRan           bool
	searched            bool
	absenceRecallForced bool

	loopTurnMaxCompletionTokens *int

	// rounds is nil without a decision model.
	rounds *rounds
	// closingAnswers is a run whose answer the closing step writes: a free turn only says that it is ready.
	closingAnswers bool

	// exit and closing record how the loop handed over to the answer step.
	exit    string
	closing *llm.ToolCallResult
}

const (
	exitFinish    = "finish"
	exitSynthesis = "synthesis"
)

// Run executes the reflect agent loop.
func Run(ctx context.Context, p Params) (*Result, error) {
	_, res, err := run(ctx, p)
	return res, err
}

func run(ctx context.Context, p Params) (*agent, *Result, error) {
	a, err := newAgent(p)
	if err != nil {
		return nil, nil, err
	}
	res, err := a.loopRun(ctx)
	if err != nil && ctx.Err() != nil {
		a.logInterrupted()
	}
	return a, res, err
}

func newAgent(p Params) (*agent, error) {
	if p.TZ == nil {
		p.TZ = time.UTC
	}
	if p.Clock == nil {
		p.Clock = clock.Real{}
	}
	if p.MaxContextTokens == 0 {
		p.MaxContextTokens = maxContextTokensFallback
	}
	if p.Encoding == nil {
		return nil, errors.New("reflect: no tokenizer encoding")
	}
	a := &agent{p: p, start: clock.MonoNow(), presenter: present.New(p.TZ, p.EvidenceTextOnly),
		availableMemoryIDs: map[string]bool{}, availableMentalModelIDs: map[string]bool{},
		availableObservationIDs: map[string]bool{}, emittedWireIDs: map[string]bool{}}
	if p.LLM != nil {
		a.llm = p.LLM
	}
	if p.MaxLLMCalls != nil {
		a.cap = &callCap{llm: a.llm, limit: *p.MaxLLMCalls}
		a.llm = a.cap
		a.p.MaxIterations = min(p.MaxIterations, *p.MaxLLMCalls)
	}
	a.limits = ShippedToolLimits
	if p.ToolLimits != nil {
		a.limits = *p.ToolLimits
	}
	for _, d := range p.Directives {
		a.directivesApplied = append(a.directivesApplied, DirectiveInfo(d))
	}
	if p.Decision != nil {
		a.rounds = newRounds(p)
	}
	a.closingAnswers = a.rounds == nil || p.AnswerAsDocument
	a.loopTurnMaxCompletionTokens = p.MaxCompletionTokens
	if a.closingAnswers && a.loopTurnMaxCompletionTokens == nil {
		n := schemaLoopTurnMaxTokens
		a.loopTurnMaxCompletionTokens = &n
	}
	promptDirectives := make([]reflectp.Directive, len(p.Directives))
	for i, d := range p.Directives {
		promptDirectives[i] = reflectp.Directive{Name: d.Name, Content: d.Content}
	}
	var rules []string
	if len(p.Directives) > 0 {
		rules = reflectp.DirectiveRules(promptDirectives)
	}
	includeExpand := p.StoreDocumentText && (p.IncludeRecall || (p.IncludeObservations && p.ObservationsShowSourceFacts))
	a.tools = reflectp.GetReflectTools(reflectp.ToolFlags{
		DirectiveRules: rules, IncludeMentalModels: p.HasMentalModels, IncludeObservations: p.IncludeObservations,
		IncludeRecall: p.IncludeRecall, IncludeExpand: includeExpand, AnswerAsDocument: p.AnswerAsDocument,
		OutputLanguage: p.OutputLanguage, AnswerReady: a.closingAnswers,
	})
	var err error
	if a.llmTools, err = llmTools(a.tools); err != nil {
		return nil, err
	}
	a.enabled = map[string]bool{}
	for _, t := range a.llmTools {
		a.enabled[t.Name] = true
		if !a.closingAnswers || !isDoneTool(t.Name) {
			a.loop = append(a.loop, t)
		}
	}
	system, err := reflectp.SystemPromptForTools(reflectp.ToolsPrompt{
		Profile: p.Profile, Context: p.Context, Directives: promptDirectives, HasMentalModels: p.HasMentalModels,
		IncludeObservations: p.IncludeObservations, Budget: p.Budget, AnswerAsDocument: p.AnswerAsDocument,
		OutputLanguage: p.OutputLanguage, AnswerReady: a.closingAnswers, IncludeRecall: p.IncludeRecall, IncludeExpand: includeExpand,
	})
	if err != nil {
		return nil, err
	}
	user := reflectp.AgentUserPrompt(p.Query, p.OutputLanguage, p.Profile.Mission, p.Clock.Now(), p.TZ)
	if p.Abstain {
		user += abstainDirective
	}
	a.messages = []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}
	for _, m := range a.messages {
		a.presenter.See(m.Content)
	}
	return a, nil
}

// llmTools converts OpenAI-format tool definitions to llm.Tool values.
func llmTools(defs []toolschema.Tool) ([]llm.Tool, error) {
	out := make([]llm.Tool, len(defs))
	for i, d := range defs {
		v, _ := d.Get("function")
		fn, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return nil, fmt.Errorf("reflect: tool %d has no function", i)
		}
		get := func(k string) any { x, _ := fn.Get(k); return x }
		name, _ := get("name").(string)
		desc, _ := get("description").(string)
		params, _ := get("parameters").(*pyjson.OrderedMap)
		out[i] = llm.Tool{Name: name, Description: desc, Parameters: params}
	}
	return out, nil
}

func (a *agent) logf(level slog.Level, format string, args ...any) {
	slog.Log(context.Background(), level, fmt.Sprintf("[REFLECT %s] ", a.p.ReflectID)+fmt.Sprintf(format, args...))
}

func (a *agent) nowMS() int64 { return a.p.Clock.Now().UnixMilli() }

func (a *agent) recordLLM(scope string, d time.Duration, in, out int64) {
	ms := d.Milliseconds()
	a.traceLLM(LLMCall{Scope: scope, DurationMS: ms, StartedAtMS: a.nowMS() - ms, InputTokens: in, OutputTokens: out})
}

func (a *agent) traceLLM(c LLMCall) {
	c.Seq = len(a.llmTrace) + len(a.toolTrace)
	a.llmTrace = append(a.llmTrace, c)
}

func (a *agent) addUsage(r *llm.ToolCallResult) {
	a.usage = a.usage.Add(llm.TokenUsage{InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
		TotalTokens: r.InputTokens + r.OutputTokens, CachedTokens: r.CachedTokens, ThoughtsTokens: r.ThoughtsTokens})
}

func (a *agent) messageValues() []any {
	out := make([]any, len(a.messages))
	for i, m := range a.messages {
		out[i] = messageValue(m)
	}
	return out
}

// countText remembers: every turn counts the whole conversation again.
func (a *agent) countText(s string) int {
	n, ok := a.counts[s]
	if !ok {
		n = a.p.Encoding.Count(s)
		if a.counts == nil {
			a.counts = map[string]int{}
		}
		a.counts[s] = n
	}
	return n
}

func (a *agent) countTokens() (int, error) {
	return reflectp.CountMessagesTokens(a.countText, a.messageValues())
}

func (a *agent) anyAvailableIDs() bool {
	return len(a.availableMemoryIDs) > 0 || len(a.availableMentalModelIDs) > 0 || len(a.availableObservationIDs) > 0
}

func cancelled(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (a *agent) answerStep(ctx context.Context, iterations int) (*Result, error) {
	if a.compacted {
		return a.forcedFinalSynthesis(ctx, iterations)
	}
	return a.finish(ctx, iterations)
}

func (a *agent) loopRun(ctx context.Context) (*Result, error) {
	p := a.p
	doneRejections := 0
	for iteration := range p.MaxIterations {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		followUp := false
		if r := a.rounds; r != nil && iteration > 0 {
			enough := iteration == 1 && r.pagesAnswered
			// The last iteration answers whatever the verdict.
			if !enough && r.landed && !r.failed && iteration < p.MaxIterations-1 {
				var err error
				if enough, followUp, err = a.judgeRound(ctx); err != nil {
					return nil, err
				}
			}
			if enough {
				return a.finish(ctx, iteration)
			}
		}
		var forced []string
		if p.HasMentalModels {
			forced = append(forced, "search_mental_models")
		}
		if p.IncludeObservations {
			forced = append(forced, "search_observations")
		}
		if p.IncludeRecall {
			forced = append(forced, "recall")
		}
		forcedStepPending := !a.forcingReleased && a.forcedStepsDone < len(forced)
		choice := llm.ToolChoice{Mode: llm.ToolChoiceRequired}
		switch {
		case forcedStepPending:
			choice = llm.ToolChoice{Mode: llm.ToolChoiceNamed, FunctionName: forced[a.forcedStepsDone]}
		case followUp && len(forced) > 0:
			choice = llm.ToolChoice{Mode: llm.ToolChoiceNamed, FunctionName: forced[len(forced)-1]}
		case a.absenceRecallForced && !a.recallRan:
			choice = llm.ToolChoice{Mode: llm.ToolChoiceNamed, FunctionName: "recall"}
		}

		if iteration == p.MaxIterations-1 {
			return a.answerStep(ctx, iteration+1)
		}
		if a.compacted && !forcedStepPending {
			return a.forcedFinalSynthesis(ctx, iteration+1)
		}

		estimated, err := a.countTokens()
		if err != nil {
			return nil, err
		}
		if forcedStepPending && estimated >= p.MaxContextTokens {
			for i := range a.messages {
				if estimated < p.MaxContextTokens {
					break
				}
				if a.messages[i].Role == "tool" {
					a.messages[i].Content = reflectp.CompactedToolResult
					a.compacted = true
					if estimated, err = a.countTokens(); err != nil {
						return nil, err
					}
				}
			}
		}
		if estimated >= p.MaxContextTokens && a.anyAvailableIDs() {
			a.logf(slog.LevelWarn, "Context budget exceeded on iteration %d: ~%d tokens >= %d limit. Forcing final synthesis.",
				iteration+1, estimated, p.MaxContextTokens)
			return a.forcedFinalSynthesis(ctx, iteration+1)
		}

		if a.rounds != nil && iteration == 0 && len(forced) > 0 {
			calls, err := a.firstRound(ctx, forced)
			if err != nil {
				return nil, err
			}
			a.sawToolCall = true
			a.forcedStepsDone = len(forced)
			if err := a.runTools(ctx, iteration, calls, estimated, true); err != nil {
				return nil, err
			}
			continue
		}

		result, overflow, err := a.loopTurn(ctx, iteration, choice)
		if err != nil {
			return nil, err
		}
		if overflow {
			return a.forcedFinalSynthesis(ctx, iteration+1)
		}

		if len(result.ToolCalls) == 0 {
			if !a.sawToolCall {
				return nil, a.noCallError(result, iteration, choice)
			}
			return a.finish(ctx, iteration+1)
		}
		a.sawToolCall = true
		if forcedStepPending {
			a.forcedStepsDone++
		}

		calls := result.ToolCalls
		ready := -1
		for i, tc := range calls {
			if a.closingAnswers && normalizeToolName(tc.Name) == "answer_ready" {
				ready = i
				break
			}
		}
		if ready >= 0 {
			readyCall := calls[ready]
			rest := make([]llm.ToolCall, 0, len(calls)-1)
			rest = append(rest, calls[:ready]...)
			rest = append(rest, calls[ready+1:]...)
			if len(rest) == 0 && !a.searched && iteration < p.MaxIterations-1 {
				wire := uniqueToolCallIDs([]llm.ToolCall{readyCall}, a.emittedWireIDs)[0]
				a.messages = append(a.messages,
					llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{wireCall(readyCall, wire)}},
					llm.Message{Role: "tool", ToolCallID: wire, Content: reflectp.ErrorToolResult(reflectp.SearchFirstError)})
				continue
			}
			if len(rest) == 0 {
				if p.IncludeRecall && !a.recallRan && !a.absenceRecallForced && iteration < p.MaxIterations-1 &&
					!answerFound(readyCall.Arguments) {
					a.absenceRecallForced = true
					a.logf(slog.LevelInfo, "answer_ready reported nothing found before recall ran; forcing recall.")
					continue
				}
				return a.answerStep(ctx, iteration+1)
			}
			calls = rest
		}

		if tc := closingDone(result); tc != nil {
			if p.Abstain && saysNothing(tc.Arguments) {
				return a.abstained(iteration + 1), nil
			}
			if a.closingAnswers || a.rounds.failed {
				return a.answerStep(ctx, iteration+1)
			}
			missing, err := missingDoneAnswer(*tc, result.FinishReason, false)
			if err != nil {
				return nil, err
			}
			if missing != "" {
				return a.answerStep(ctx, iteration+1)
			}
			res, err := a.processFreeDone(ctx, *tc, result.FinishReason, iteration+1)
			var inv *doc.SectionsInvalidError
			if !errors.As(err, &inv) {
				return res, err
			}
			doneRejections++
			a.logf(slog.LevelWarn, "done document rejected (attempt %d): %s", doneRejections, inv.Error())
			if doneRejections > maxDocumentRejections || iteration >= p.MaxIterations-1 {
				return nil, err
			}
			a.messages = append(a.messages, a.documentRejectionMessages(*tc, inv.Errors, reflectp.DoneRejectedInstruction)...)
			continue
		}

		round := false
		if a.rounds != nil && iteration > 0 && !a.rounds.failed && len(forced) > 0 {
			calls, round = a.followUp(forced, calls, iteration)
		}
		if err := a.runTools(ctx, iteration, calls, estimated, round); err != nil {
			return nil, err
		}
	}
	return nil, &NoAnswerError{Msg: fmt.Sprintf("Reflect exhausted its %d iteration(s) without producing an answer "+
		"(%d tool call(s) made).", p.MaxIterations, a.totalToolsCalled)}
}

// loopTurn is one free or forced turn, retried once in place; overflow reports a context-window
// error, which hands over to the standalone synthesis.
func (a *agent) loopTurn(ctx context.Context, iteration int, choice llm.ToolChoice) (*llm.ToolCallResult, bool, error) {
	strict := a.p.StrictToolTurns
	errorsSeen := 0
	for {
		start := clock.MonoNow()
		res, err := a.llm.CallWithTools(ctx, llm.ToolCallParams{
			Messages: a.messages, Tools: a.loop, DeclaredTools: a.llmTools, Scope: "reflect_tool_call",
			ToolChoice: choice, Temperature: a.p.Temperature, StrictSchema: &strict,
			MaxCompletionTokens: a.loopTurnMaxCompletionTokens,
		})
		if err == nil {
			a.addUsage(res)
			a.recordLLM(fmt.Sprintf("agent_%d", iteration+1), clock.Since(start), res.InputTokens, res.OutputTokens)
			return res, false, nil
		}
		var limit *LLMCallLimitError
		if cancelled(ctx, err) || errors.As(err, &limit) {
			return nil, false, err
		}
		d := clock.Since(start)
		errorsSeen++
		a.logf(slog.LevelWarn, "LLM error on iteration %d: %s (%dms, 0ms queued)", iteration+1, err.Error(), d.Milliseconds())
		a.recordLLM(fmt.Sprintf("agent_%d_err", iteration+1), d, 0, 0)
		if isContextOverflowError(err) {
			a.logf(slog.LevelWarn, "Context window exceeded on iteration %d, forcing final synthesis from gathered evidence.",
				iteration+1)
			return nil, true, nil
		}
		if errorsSeen < 2 {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			continue
		}
		return nil, false, err
	}
}

func (a *agent) noCallError(result *llm.ToolCallResult, iteration int, choice llm.ToolChoice) error {
	snippet := ""
	if result.Content != nil {
		snippet = pyfmt.Strip(*result.Content)
	}
	if pyfmt.Len(snippet) > 500 {
		snippet = pyfmt.Slice(snippet, 0, 500) + "..."
	}
	detail := " The model returned no content."
	if snippet != "" {
		detail = " Response: " + pyval.Repr(snippet)
	}
	requested := choice.FunctionName
	if requested == "" {
		requested = string(choice.Mode)
	}
	finish := "None"
	if result.FinishReason != "" {
		finish = pyval.Repr(result.FinishReason)
	}
	return &ToolCallError{Msg: fmt.Sprintf("Reflect needs a model that follows a response schema, but %s/%s produced no "+
		"usable call during initial tool selection (iteration=%d, tool_choice=%s, finish_reason=%s).",
		a.p.LLM.Name, a.p.LLM.Model, iteration+1, pyval.Repr(requested), finish) + detail}
}

type toolOutcome struct {
	output     *pyjson.OrderedMap
	pictures   []knowledge.Picture
	durationMS int64
	err        error
}

func endToolSpan(ctx context.Context, span *tracing.Span, tc llm.ToolCall, args *pyjson.OrderedMap, o *toolOutcome) {
	span.SetStr("hindsight.tool.name", normalizeToolName(tc.Name))
	span.SetStr("hindsight.tool.id", tc.ID)
	if text, err := pyjson.Dumps(args, pyjson.Options{}); err == nil {
		span.SetStr("hindsight.tool.arguments", text)
	}
	switch {
	case o.err != nil && cancelled(ctx, o.err):
		span.End()
		return
	case o.err != nil:
		span.SetStatus(tracing.StatusError, pyerrors.Str(o.err))
		span.RecordError(o.err)
	default:
		if msg, failed := o.output.Get("error"); failed {
			span.SetStatus(tracing.StatusError, pyStr(msg))
		} else {
			span.SetStatus(tracing.StatusOK, "")
		}
	}
	span.SetInt("hindsight.tool.duration_ms", o.durationMS)
	span.End()
}

// runTools answers one turn's calls: an unknown name gets an error result, the others run in
// parallel and their results are appended in the order the model made the calls. A decision model
// cuts the results of a round.
func (a *agent) runTools(ctx context.Context, iteration int, calls []llm.ToolCall, estimated int, round bool) error {
	p := a.p
	var allowed []llm.ToolCall
	var allowedPos []int
	outputs := make([]string, len(calls))
	for pos, tc := range calls {
		norm := normalizeToolName(tc.Name)
		if !a.enabled[norm] && norm != "done" {
			outputs[pos] = reflectp.ErrorToolResult(reflectp.ToolNotAvailable(norm))
			continue
		}
		allowed = append(allowed, tc)
		allowedPos = append(allowedPos, pos)
	}
	wire := uniqueToolCallIDs(calls, a.emittedWireIDs)
	assistant := make([]llm.ToolCall, len(calls))
	for i, tc := range calls {
		assistant[i] = wireCall(tc, wire[i])
	}
	if a.rounds != nil {
		a.rounds.start = len(a.messages)
	}
	a.messages = append(a.messages, llm.Message{Role: "assistant", ToolCalls: assistant})

	ceiling := resolveToolArgCeiling(p.MaxContextTokens-estimated, len(allowed))
	outcomes := make([]toolOutcome, len(allowed))
	resolved := make([]*pyjson.OrderedMap, len(allowed))
	for i, tc := range allowed {
		resolved[i] = resolveArguments(a.presenter, tc.Arguments)
	}
	startedAt := a.nowMS()
	var wg sync.WaitGroup
	for i, tc := range allowed {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := clock.MonoNow()
			o := &outcomes[i]
			ctx, span := ctx, (*tracing.Span)(nil)
			if tracing.Enabled() {
				ctx, span = tracing.Start(ctx, "hindsight.reflect_tool_exec."+normalizeToolName(tc.Name))
			}
			o.output, o.pictures, o.err = a.executeTool(ctx, tc.Name, resolved[i], ceiling)
			o.durationMS = clock.Since(start).Milliseconds()
			if span.Recording() {
				endToolSpan(ctx, span, tc, resolved[i], o)
			}
		}()
	}
	wg.Wait()
	a.totalToolsCalled += len(allowed)
	var pictures []knowledge.Picture
	if a.rounds != nil {
		failed := slices.ContainsFunc(outcomes, func(o toolOutcome) bool { return o.err != nil })
		if round && !failed {
			if err := a.cutRound(ctx, iteration, allowed, outcomes); err != nil {
				return err
			}
		}
		a.rounds.landed = round
	}

	for i, tc := range allowed {
		o := outcomes[i]
		if o.err != nil {
			if cancelled(ctx, o.err) {
				return o.err
			}
			a.logf(slog.LevelWarn, "Tool %s failed with exception: %s", tc.Name, o.err.Error())
			return &ToolExecutionError{Msg: fmt.Sprintf("Reflect tool '%s' failed on iteration %d: %s",
				normalizeToolName(tc.Name), iteration+1, o.err.Error()), Err: o.err}
		}
		if err := a.takeResult(iteration, allowedPos[i], tc, o, ceiling, startedAt, outputs, !round || a.rounds.pagesAnswered); err != nil {
			return err
		}
		pictures = append(pictures, o.pictures...)
	}
	for i, out := range outputs {
		a.messages = append(a.messages, llm.Message{Role: "tool", ToolCallID: wire[i], Content: out})
	}
	if len(pictures) > 0 {
		a.pictures = append(a.pictures, pictures...)
		a.messages = append(a.messages, llm.Message{Role: "user", Parts: pictureParts(pictures)})
	}
	return nil
}

func (a *agent) takeResult(iteration, pos int, tc llm.ToolCall, o toolOutcome, ceiling int, startedAt int64, outputs []string, mayRelease bool) error {
	output := o.output
	name := normalizeToolName(tc.Name)
	errVal, hasErr := output.Get("error")
	if hasErr {
		a.logf(slog.LevelWarn, "Tool %s returned error: %s", name, pyStr(errVal))
	}
	if retrievalTools[name] && !hasErr {
		a.searched = true
	}
	releases := false
	switch name {
	case "search_mental_models":
		if models, ok := output.Get("mental_models"); ok {
			for _, m := range listItems(models) {
				if id, ok := itemID(m); ok {
					a.availableMentalModelIDs[id] = true
				}
			}
			if !a.forcingReleased && mayRelease && pyfmt.Lower(budgetOrLow(a.p.Budget)) != "high" && pyval.Truthy(models) &&
				allMentalModelsUsableAndFresh(output) {
				a.forcingReleased = true
				releases = true
				a.logf(slog.LevelInfo, "Fresh mental models sufficient on iteration %d; releasing forced lower-level "+
					"retrieval to free turns.", iteration+1)
			}
		}
	case "read_mental_models":
		if pages, ok := output.Get("mental_models"); ok {
			for _, m := range listItems(pages) {
				if id, ok := itemID(m); ok {
					a.availableMentalModelIDs[id] = true
				}
			}
		}
	case "search_observations":
		if obs, ok := output.Get("observations"); ok {
			for _, m := range listItems(obs) {
				if id, ok := itemID(m); ok {
					a.availableObservationIDs[id] = true
				}
			}
		}
	}
	if name == "recall" {
		a.recallRan = true
	}
	mems, err := tools.ReturnedMemories(name, output)
	if err != nil {
		return err
	}
	for _, m := range mems {
		a.availableMemoryIDs[m.ID] = true
	}

	presented, err := a.presenter.Present(output)
	if err != nil {
		return err
	}
	if pm, ok := presented.(*pyjson.OrderedMap); ok && releases {
		withGuidance := pyjson.NewOrderedMap()
		for k, v := range pm.All() {
			withGuidance.Set(k, v)
		}
		withGuidance.Set("guidance", reflectp.FreshPagesGuidance)
		presented = withGuidance
	}
	text, err := pyjson.Dumps(presented, pyjson.Options{DefaultStr: true})
	if err != nil {
		return err
	}
	outputs[pos] = text

	input := pyjson.NewOrderedMap()
	input.Set("tool", tc.Name)
	if tc.Arguments != nil {
		for k, v := range tc.Arguments.All() {
			input.Set(k, v)
		}
	}
	var reason *string
	if tc.Arguments != nil {
		if v, ok := tc.Arguments.Get("reason"); ok && v != nil {
			s, ok := v.(string)
			if !ok {
				return &pyval.Exception{Class: "ValidationError", Msg: "1 validation error for ToolCall\nreason\n  Input should be a valid string"}
			}
			reason = &s
		}
	}
	a.toolTrace = append(a.toolTrace, ToolCall{Tool: tc.Name, Reason: reason, Input: input, Output: output,
		DurationMS: o.durationMS, StartedAtMS: startedAt,
		Seq: len(a.llmTrace) + len(a.toolTrace), Iteration: iteration + 1})
	chars := 0
	if s, err := pyjson.Dumps(output, pyjson.Options{}); err == nil {
		chars = pyfmt.Len(s)
	}
	a.toolSummary = append(a.toolSummary, summaryEntry{tool: tc.Name,
		inputSummary: summarizeInput(tc.Name, argsOf(tc.Arguments), a.limits, ceiling), durationMS: o.durationMS, outputChars: chars})
	a.contextHistory = append(a.contextHistory, historyEntry{Tool: tc.Name, Input: input, Output: presented})
	return nil
}

func budgetOrLow(b string) string {
	if b == "" {
		return "low"
	}
	return b
}

func listItems(v any) []any {
	l, _ := v.([]any)
	return l
}

func itemID(v any) (string, bool) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return "", false
	}
	id, ok := m.Get("id")
	if !ok {
		return "", false
	}
	return pyStr(id), true
}

// allMentalModelsUsableAndFresh says whether every model of a search result is explicitly fresh
// and has text to answer from.
func allMentalModelsUsableAndFresh(output *pyjson.OrderedMap) bool {
	models, _ := output.Get("mental_models")
	for _, v := range listItems(models) {
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return false
		}
		if stale, ok := m.Get("is_stale"); !ok || stale != false {
			return false
		}
		text, _ := m.Get("snippet")
		if !pyval.Truthy(text) {
			text, _ = m.Get("content")
		}
		if !pyval.Truthy(text) {
			text = ""
		}
		if pyfmt.Strip(pyStr(text)) == "" {
			return false
		}
	}
	return true
}

// answerFound reads answer_found leniently: only an explicit false (or "false") is not found.
// abstainDirective closes the opening user turn of an Abstain reflect.
const abstainDirective = "\n\nIf what you retrieved does not state what this asks for, answer nothing: call done with " +
	"answer_found false and an empty answer. Never write an answer saying that nothing was found."

// saysNothing is a done that reports nothing found, or carries neither an answer nor a document.
func saysNothing(args *pyjson.OrderedMap) bool {
	if !answerFound(args) {
		return true
	}
	if args == nil {
		return true
	}
	answer, _ := args.Get("answer")
	s, ok := answer.(string)
	document, _ := args.Get("document")
	return (!ok || pyfmt.Strip(s) == "") && !pyval.Truthy(document)
}

// abstained is the empty answer an Abstain caller asked for, in place of searching on or failing.
func (a *agent) abstained(iterations int) *Result {
	a.logf(slog.LevelInfo, "Abstained: what was retrieved does not answer the request.")
	res := a.partialResult(iterations)
	res.Abstained = true
	return res
}

func answerFound(args *pyjson.OrderedMap) bool {
	if args == nil {
		return true
	}
	v, ok := args.Get("answer_found")
	if !ok {
		return true
	}
	if s, ok := v.(string); ok {
		return pyfmt.Lower(pyfmt.Strip(s)) != "false"
	}
	return v != false
}

func isContextOverflowError(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, phrase := range []string{"context_length_exceeded", "context length exceeded", "maximum context length",
		"prompt_too_long", "prompt is too long", "resource_exhausted", "input is too long", "too many tokens",
		"longer than the context length", "exceeds the available context size"} {
		if strings.Contains(msg, phrase) {
			return true
		}
	}
	return false
}

// resolveToolArgCeiling bounds one tool call's token arguments by the context left, shared across
// the calls running at once.
func resolveToolArgCeiling(remaining, concurrent int) int {
	n := max(1, concurrent)
	share := remaining / n
	if remaining%n != 0 && (remaining < 0) != (n < 0) {
		share--
	}
	return max(toolArgMinTokens, min(toolArgMaxTokens, share))
}

func resolveArguments(p *present.Presenter, args *pyjson.OrderedMap) *pyjson.OrderedMap {
	if args == nil {
		return pyjson.NewOrderedMap()
	}
	if m, ok := p.Resolve(args).(*pyjson.OrderedMap); ok {
		return m
	}
	return args
}

func argsOf(m *pyjson.OrderedMap) *pyjson.OrderedMap {
	if m == nil {
		return pyjson.NewOrderedMap()
	}
	return m
}

func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

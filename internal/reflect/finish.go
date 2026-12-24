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
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonparse"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const (
	maxDocumentRejections   = 1
	maxEmptyAnswerReasks    = 1
	splitSynthesisWarnChunk = 4
)

var completedFinishReasons = []string{"stop", "tool_calls", "function_call", "end_turn"}

// askForDone asks for the answer as a done call on the conversation it was gathered in, with
// done's id fields limited to the handles given out. Nil when the last message is not a tool
// result or the call fails.
func (a *agent) askForDone(ctx context.Context, feedback []llm.Message) (*llm.ToolCallResult, error) {
	if len(a.messages) == 0 || a.messages[len(a.messages)-1].Role != "tool" {
		return nil, nil
	}
	limited, err := reflectp.WithCitedHandles(a.tools, a.presenter.Aliases)
	if err != nil {
		return nil, err
	}
	limitedTools, err := llmTools(limited)
	if err != nil {
		return nil, err
	}
	msgs := make([]llm.Message, 0, len(a.messages)+1+len(feedback))
	msgs = append(msgs, a.messages...)
	msgs = append(msgs, llm.Message{Role: "user",
		Content: reflectp.DoneRequestPrompt(a.p.Query, a.p.MaxTokens, a.p.OutputLanguage, a.p.AnswerAsDocument)})
	msgs = append(msgs, feedback...)
	strict := a.p.StrictToolTurns
	start := clock.MonoNow()
	res, err := a.llm.CallWithTools(ctx, llm.ToolCallParams{
		Messages: msgs, Tools: limitedTools, DeclaredTools: a.llmTools, Scope: "reflect",
		ToolChoice:  llm.ToolChoice{Mode: llm.ToolChoiceNamed, FunctionName: "done"},
		Temperature: a.p.Temperature, StrictSchema: &strict, MaxCompletionTokens: a.p.MaxCompletionTokens,
		AcceptReply: func(r *llm.ToolCallResult) bool { return closingDoneUsable(r, a.p.AnswerAsDocument) },
	})
	if err != nil {
		var limit *LLMCallLimitError
		if cancelled(ctx, err) || errors.As(err, &limit) {
			return nil, err
		}
		a.logf(slog.LevelWarn, "closing done call failed, using the standalone prompt: %s", err.Error())
		return nil, nil
	}
	a.addUsage(res)
	a.recordLLM("closing_done", clock.Since(start), res.InputTokens, res.OutputTokens)
	return res, nil
}

// documentRejectionMessages are the rejected done call and why, as the messages that re-ask for it.
func (a *agent) documentRejectionMessages(call llm.ToolCall, errs []string, instruction string) []llm.Message {
	wire := uniqueToolCallIDs([]llm.ToolCall{call}, a.emittedWireIDs)[0]
	return []llm.Message{
		{Role: "assistant", ToolCalls: []llm.ToolCall{wireCall(call, wire)}},
		{Role: "tool", ToolCallID: wire, Content: reflectp.ErrorToolResult(instruction + strings.Join(errs, "; "))},
	}
}

func closingDone(reply *llm.ToolCallResult) *llm.ToolCall {
	if reply == nil {
		return nil
	}
	for i := range reply.ToolCalls {
		if isDoneTool(reply.ToolCalls[i].Name) {
			return &reply.ToolCalls[i]
		}
	}
	return nil
}

// closingDoneUsable reports whether the closing reply names a done whose payload decodes and holds an answer.
func closingDoneUsable(reply *llm.ToolCallResult, asDocument bool) bool {
	call := closingDone(reply)
	if call == nil {
		return false
	}
	if _, err := doneArguments(*call, reply.FinishReason); err != nil {
		return false
	}
	missing, err := missingDoneAnswer(*call, reply.FinishReason, asDocument)
	return err == nil && missing == ""
}

// finish produces the answer of a loop that stopped retrieving: through done when the model makes
// the call, else through the standalone synthesis.
func (a *agent) finish(ctx context.Context, iterations int) (*Result, error) {
	a.exit = exitFinish
	var feedback []llm.Message
	rejections, emptyAnswers := 0, 0
	for {
		reply, err := a.askForDone(ctx, feedback)
		if err != nil {
			return nil, err
		}
		if reply != nil {
			a.closing = reply
		}
		closing := closingDone(reply)
		if closing != nil && emptyAnswers < maxEmptyAnswerReasks && !a.cap.spent() {
			missing, err := missingDoneAnswer(*closing, reply.FinishReason, a.p.AnswerAsDocument)
			if err != nil {
				return nil, err
			}
			if missing != "" {
				emptyAnswers++
				a.logf(slog.LevelWarn, "closing done carried no answer; asking once more")
				feedback = a.documentRejectionMessages(*closing, []string{missing}, reflectp.DoneEmptyInstruction)
				continue
			}
		}
		if closing == nil {
			if rejections > 0 {
				return nil, &doc.SectionsInvalidError{Errors: []string{"(closing done): the model would not re-emit the document"}}
			}
			if reply != nil {
				a.logf(slog.LevelWarn, "closing done reply named no done call; answering through the standalone synthesis prompt")
			}
			return a.forcedFinalSynthesis(ctx, iterations)
		}
		if a.p.Abstain && saysNothing(closing.Arguments) {
			return a.abstained(iterations), nil
		}
		res, err := a.processClosing(ctx, *closing, reply.FinishReason, iterations)
		var inv *doc.SectionsInvalidError
		if !errors.As(err, &inv) {
			return res, err
		}
		rejections++
		a.logf(slog.LevelWarn, "closing done document rejected (attempt %d): %s", rejections, inv.Error())
		if rejections > maxDocumentRejections {
			return nil, err
		}
		feedback = a.documentRejectionMessages(*closing, inv.Errors, reflectp.DoneRejectedInstruction)
	}
}

func (a *agent) processClosing(ctx context.Context, call llm.ToolCall, finishReason string, iterations int) (*Result, error) {
	args, err := doneArguments(call, finishReason)
	if err != nil {
		return nil, err
	}
	return a.processDoneTool(ctx, a.presenter.Resolve(args), iterations, finishReason)
}

// doneArguments are done's arguments, decoding a payload the provider kept as {"_raw": text}.
func doneArguments(call llm.ToolCall, finishReason string) (any, error) {
	args := call.Arguments
	if args == nil {
		return pyjson.NewOrderedMap(), nil
	}
	raw, ok := args.Get("_raw")
	text, isStr := raw.(string)
	if !ok || args.Len() != 1 || !isStr {
		return args, nil
	}
	v, err := pyjson.LoadsString(text)
	if err == nil {
		return v, nil
	}
	var de *pyjson.DecodeError
	if !errors.As(err, &de) {
		return nil, err
	}
	if slices.Contains(completedFinishReasons, finishReason) {
		repaired, rerr := jsonparse.Repair(text)
		if rerr != nil {
			return nil, rerr
		}
		if m, ok := repaired.(*pyjson.OrderedMap); ok && m.Len() > 0 {
			slog.Warn(fmt.Sprintf("[REFLECT] repaired malformed done arguments (%s at char %d)", de.Msg, de.Pos))
			return m, nil
		}
	}
	return nil, &doc.SectionsInvalidError{Errors: []string{fmt.Sprintf(
		"arguments: not valid JSON (%s at char %d of %d); check the closing brackets", de.Msg, de.Pos, pyfmt.Len(text))}}
}

// missingDoneAnswer says why done holds no answer, in words the model can fix; "" if it holds one.
func missingDoneAnswer(call llm.ToolCall, finishReason string, asDocument bool) (string, error) {
	args, err := doneArguments(call, finishReason)
	var inv *doc.SectionsInvalidError
	if errors.As(err, &inv) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	md, err := pyval.Get(args, "markdown", nil)
	if err != nil {
		return "", err
	}
	text := md
	if _, ok := md.(string); !ok {
		if text, err = pyval.Get(args, "answer", nil); err != nil {
			return "", err
		}
	}
	if s, ok := text.(string); ok && pyfmt.Strip(s) != "" {
		return "", nil
	}
	return reflectp.MissingDoneAnswer(asDocument), nil
}

// citedIDs are the ids of a done id field that were retrieved; a field that is not a list cites none.
func citedIDs(v any, available map[string]bool) []string {
	l, ok := v.([]any)
	if !ok {
		return []string{}
	}
	out := []string{}
	for _, x := range l {
		if s, ok := x.(string); ok && available[s] {
			out = append(out, s)
		}
	}
	return out
}

func mapDocumentText(d doc.Document, fn func(string) string) doc.Document {
	out := doc.Document{Version: d.Version, Sections: make([]doc.Section, len(d.Sections))}
	for i, s := range d.Sections {
		blocks := make([]doc.Block, len(s.Blocks))
		for j, b := range s.Blocks {
			blocks[j] = doc.Block{ID: b.ID, Text: fn(b.Text)}
		}
		out.Sections[i] = doc.Section{ID: s.ID, Heading: fn(s.Heading), Level: s.Level, Blocks: blocks}
	}
	return out
}

// processDoneTool turns done's (resolved) arguments into the result: the answer or the markdown
// page, capped to the length budget, cited ids that were retrieved, and the structured output.
func (a *agent) processDoneTool(ctx context.Context, argv any, iterations int, finishReason string) (*Result, error) {
	args, ok := argv.(*pyjson.OrderedMap)
	if !ok {
		return nil, &pyval.Exception{Class: "AttributeError", Msg: "'" + pyval.TypeName(argv) + "' object has no attribute 'get'"}
	}
	var document *doc.Document
	var answer string
	if md, ok := args.Get("markdown"); ok && isString(md) {
		d := doc.SplitMarkdown(md.(string))
		document = &d
		answer = pyfmt.Strip(doc.RenderDocument(d))
	} else {
		v, has := args.Get("answer")
		if !has {
			v = ""
		}
		s, ok := v.(string)
		if !ok {
			return nil, &pyval.Exception{Class: "AttributeError", Msg: "'" + pyval.TypeName(v) + "' object has no attribute 'strip'"}
		}
		answer = pyfmt.Strip(s)
	}
	if answer == "" {
		keys := args.Keys()
		slices.Sort(keys)
		fr := "None"
		if finishReason != "" {
			fr = finishReason
		}
		return nil, &NoAnswerError{Msg: fmt.Sprintf("Reflect's done tool returned no answer (iteration %d, "+
			"%d tool call(s) made): the done call carried no usable answer and no markdown page (finish_reason=%s, "+
			"argument keys: %s). If the model's output was cut off mid-tool-call, the answer field may have arrived "+
			"empty; an empty markdown page produces the same signature.", iterations, a.totalToolsCalled, fr, pyval.ReprStrings(keys))}
	}

	rw, err := a.rewriteToLengthBudget(ctx, answer, document)
	if err != nil {
		return nil, err
	}
	if rw.applied {
		document, answer = rw.structure, rw.markdown
		a.applyRewrite(rw)
	}
	answer = a.presenter.DropUnseenIDs(answer)
	if document != nil {
		d := mapDocumentText(*document, a.presenter.DropUnseenIDs)
		document = &d
	}
	res := a.partialResult(iterations)
	res.Text = answer
	res.Document = document
	res.UsedMemoryIDs = citedIDs(get(args, "memory_ids"), a.availableMemoryIDs)
	res.UsedMentalModelIDs = citedIDs(get(args, "mental_model_ids"), a.availableMentalModelIDs)
	res.UsedObservationIDs = citedIDs(get(args, "observation_ids"), a.availableObservationIDs)
	if a.hasResponseSchema() && a.llm != nil && answer != "" {
		if err := a.structuredOutput(ctx, res, answer); err != nil {
			return nil, err
		}
	}
	a.logCompletion(answer, iterations, "done")
	return res, nil
}

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

func (a *agent) structuredOutput(ctx context.Context, res *Result, answer string) error {
	so, err := generateStructuredOutput(ctx, a.llm, answer, a.p.ResponseSchema, a.p.ReflectID, a.p.MaxTokens,
		a.deterministicTemperature(), a.p.StrictStructured)
	if err != nil {
		return err
	}
	res.StructuredOutput, res.StructuredOutputError = so.Output, so.Error
	a.usage = a.usage.Add(so.Usage)
	res.Usage = a.usage
	return nil
}

func (a *agent) deterministicTemperature() *float64 {
	if a.p.Temperature == nil {
		return nil
	}
	zero := 0.0
	return &zero
}

func (a *agent) applyRewrite(rw lengthRewrite) {
	a.usage = a.usage.Add(rw.usage)
	ms := rw.duration.Milliseconds()
	a.traceLLM(LLMCall{Scope: "final_rewrite", DurationMS: ms, StartedAtMS: a.nowMS() - ms,
		InputTokens: rw.usage.InputTokens, OutputTokens: rw.usage.OutputTokens})
}

type lengthRewrite struct {
	applied   bool
	markdown  string
	structure *doc.Document
	duration  time.Duration
	usage     llm.TokenUsage
}

// documentFromRewrite reads a shortened document back, or refuses it with a
// *doc.SectionsInvalidError.
func documentFromRewrite(rewritten string) (doc.Canonical, error) {
	text := pyfmt.Strip(rewritten)
	if text == "" {
		return doc.Canonical{}, &doc.SectionsInvalidError{Errors: []string{"(response): empty"}}
	}
	payload, err := jsonparse.Parse(text)
	if err != nil {
		var de *pyjson.DecodeError
		if errors.As(err, &de) {
			return doc.Canonical{}, &doc.SectionsInvalidError{Errors: []string{"(response): not JSON (" + de.Msg + ")"}}
		}
		return doc.Canonical{}, err
	}
	m, ok := payload.(*pyjson.OrderedMap)
	if !ok || !pyval.Truthy(get(m, "sections")) {
		return doc.Canonical{}, &doc.SectionsInvalidError{Errors: []string{"(response): expected an object with a non-empty 'sections' array"}}
	}
	d, err := doc.DocumentFromSections(m)
	if err != nil {
		return doc.Canonical{}, err
	}
	rendered := pyfmt.Strip(doc.RenderDocument(d))
	if rendered == "" {
		return doc.Canonical{}, &doc.SectionsInvalidError{Errors: []string{"(response): the sections rendered to nothing"}}
	}
	return doc.Canonical{Markdown: rendered, Structure: d}, nil
}

// rewriteToLengthBudget shortens the answer to the caller's visible-length budget when it overruns
// it: as text, or for a document as sections (re-asked once, else the document stands).
func (a *agent) rewriteToLengthBudget(ctx context.Context, answer string, document *doc.Document) (lengthRewrite, error) {
	budget := a.p.MaxTokens
	if a.llm == nil || budget == nil || a.p.Encoding.Count(answer) <= *budget {
		return lengthRewrite{markdown: answer, structure: document}, nil
	}
	start := clock.MonoNow()
	msgs := reflectp.LengthRewriteMessages(answer, a.p.Query, document != nil, *budget)
	var usage llm.TokenUsage
	call := func() (string, error) {
		r, err := a.llm.Call(ctx, llm.Request{Messages: msgs, Scope: "reflect", Temperature: a.p.Temperature,
			MaxCompletionTokens: a.p.MaxCompletionTokens})
		if err != nil {
			return "", err
		}
		usage = usage.Add(r.Usage)
		s, _ := r.Content.(string)
		return s, nil
	}
	done := func(markdown string, structure *doc.Document) lengthRewrite {
		u := usage
		u.TotalTokens = u.InputTokens + u.OutputTokens
		return lengthRewrite{applied: true, markdown: markdown, structure: structure, duration: clock.Since(start), usage: u}
	}
	var limit *LLMCallLimitError
	if document != nil {
		rejections := 0
		for {
			rewritten, err := call()
			if errors.As(err, &limit) {
				if rejections > 0 {
					return done(answer, document), nil
				}
				return lengthRewrite{markdown: answer, structure: document}, nil
			}
			if err != nil {
				return lengthRewrite{}, err
			}
			trimmed, err := documentFromRewrite(rewritten)
			var inv *doc.SectionsInvalidError
			if errors.As(err, &inv) {
				rejections++
				slog.Warn(fmt.Sprintf("[REFLECT] length-rewrite document rejected (attempt %d): %s", rejections, inv.Error()))
				if rejections > maxDocumentRejections {
					return done(answer, document), nil
				}
				msgs = append(msgs, reflectp.LengthRewriteReask(rewritten, inv.Errors)...)
				continue
			}
			if err != nil {
				return lengthRewrite{}, err
			}
			return done(trimmed.Markdown, &trimmed.Structure), nil
		}
	}
	rewritten, err := call()
	if errors.As(err, &limit) {
		return lengthRewrite{markdown: answer}, nil
	}
	if err != nil {
		return lengthRewrite{}, err
	}
	if s := pyfmt.Strip(rewritten); s != "" {
		return done(s, nil), nil
	}
	return done(answer, nil), nil
}

// trackedCall is one tool-less LLM call with its usage and trace entry; the reply is stripped.
func (a *agent) trackedCall(ctx context.Context, prompt, scope, system string, temperature *float64, maxTokens *int, pictures []knowledge.Picture) (string, llm.TokenUsage, LLMCall, error) {
	if temperature == nil {
		temperature = a.p.Temperature
	}
	user := llm.Message{Role: "user", Content: prompt}
	if len(pictures) > 0 {
		user = llm.Message{Role: "user", Parts: append([]any{object("type", "text", "text", prompt)}, pictureParts(pictures)...)}
	}
	start := clock.MonoNow()
	r, err := a.llm.Call(ctx, llm.Request{
		Messages: []llm.Message{{Role: "system", Content: system}, user},
		Scope:    "reflect", Temperature: temperature, MaxCompletionTokens: maxTokens,
	})
	if err != nil {
		return "", llm.TokenUsage{}, LLMCall{}, err
	}
	ms := clock.Since(start).Milliseconds()
	s, _ := r.Content.(string)
	u := r.Usage
	u.TotalTokens = u.InputTokens + u.OutputTokens
	return pyfmt.Strip(s), u, LLMCall{Scope: scope, DurationMS: ms, StartedAtMS: a.nowMS() - ms,
		InputTokens: r.Usage.InputTokens, OutputTokens: r.Usage.OutputTokens}, nil
}

func (a *agent) tracked(ctx context.Context, prompt, scope, system string, temperature *float64, maxTokens *int, pictures []knowledge.Picture) (string, error) {
	s, u, c, err := a.trackedCall(ctx, prompt, scope, system, temperature, maxTokens, pictures)
	if err != nil {
		return "", err
	}
	a.usage = a.usage.Add(u)
	a.traceLLM(c)
	return s, nil
}

// forcedFinalSynthesis answers without tools from the gathered tool results: one call when they
// fit the budget, else claims extracted per chunk in parallel and one reduce call over them.
func (a *agent) forcedFinalSynthesis(ctx context.Context, iterations int) (*Result, error) {
	a.exit = exitSynthesis
	p := a.p
	directives := make([]reflectp.Directive, len(p.Directives))
	for i, d := range p.Directives {
		directives[i] = reflectp.Directive{Name: d.Name, Content: d.Content}
	}
	system, err := reflectp.FinalSystemPrompt(p.Profile.Mission, p.OutputLanguage, directives, p.TZ, p.Clock)
	if err != nil {
		return nil, err
	}
	chunks := reflectp.SplitContextHistory(p.Encoding, a.contextHistory, p.MaxContextTokens)
	var answer string
	if len(chunks) <= 1 {
		history := a.contextHistory
		if len(chunks) == 1 {
			history = chunks[0]
		}
		prompt := reflectp.FinalPrompt(p.Encoding, p.Query, history, p.Profile, p.Context, p.MaxContextTokens,
			p.MaxTokens, p.OutputLanguage, p.AnswerAsDocument)
		if answer, err = a.tracked(ctx, prompt, "final", system, nil, p.MaxCompletionTokens, a.pictures); err != nil {
			return nil, err
		}
	} else {
		level := slog.LevelInfo
		if len(chunks) > splitSynthesisWarnChunk {
			level = slog.LevelWarn
		}
		a.logf(level, "Retrieved data exceeds the context budget; split synthesis over %d chunks.", len(chunks))
		type mapped struct {
			text  string
			usage llm.TokenUsage
			call  LLMCall
			err   error
		}
		out := make([]mapped, len(chunks))
		temp := a.deterministicTemperature()
		var wg sync.WaitGroup
		for i, chunk := range chunks {
			wg.Go(func() {
				var m mapped
				m.text, m.usage, m.call, m.err = a.trackedCall(ctx, reflectp.ChunkClaimsPrompt(p.Query, chunk),
					fmt.Sprintf("final_map_%d", i+1), reflectp.ClaimsSystemPrompt, temp, p.MaxCompletionTokens, nil)
				out[i] = m
			})
		}
		wg.Wait()
		sections := make([]string, len(chunks))
		for i, m := range out {
			if m.err != nil {
				return nil, m.err
			}
			a.usage = a.usage.Add(m.usage)
			a.traceLLM(m.call)
			sections[i] = m.text
		}
		prompt := reflectp.ReducePrompt(p.Query, sections, p.Profile, p.Context, p.MaxTokens, p.OutputLanguage, p.AnswerAsDocument)
		if answer, err = a.tracked(ctx, prompt, "final", system, nil, p.MaxCompletionTokens, a.pictures); err != nil {
			return nil, err
		}
	}
	if pyfmt.Strip(answer) == "" && p.Abstain {
		return a.abstained(iterations), nil
	}
	if pyfmt.Strip(answer) == "" {
		return nil, &NoAnswerError{Msg: fmt.Sprintf("Reflect's final synthesis returned no text after %d iteration(s) "+
			"over %d context chunk(s).", iterations, len(chunks))}
	}
	answer = a.presenter.ResolveText(answer)
	rw, err := a.rewriteToLengthBudget(ctx, answer, nil)
	if err != nil {
		return nil, err
	}
	if rw.applied {
		answer = rw.markdown
		a.applyRewrite(rw)
	}
	answer = a.presenter.DropUnseenIDs(answer)
	res := a.partialResult(iterations)
	res.Text = answer
	if a.hasResponseSchema() {
		if err := a.structuredOutput(ctx, res, answer); err != nil {
			return nil, err
		}
	}
	a.logCompletion(answer, iterations, "forced")
	return res, nil
}

func (a *agent) hasResponseSchema() bool {
	return a.p.ResponseSchema != nil && a.p.ResponseSchema.Len() > 0
}

func (a *agent) partialResult(iterations int) *Result {
	return &Result{Iterations: iterations, ToolsCalled: a.totalToolsCalled, ToolTrace: a.toolTrace,
		LLMTrace: a.llmTrace, Usage: a.usage, DirectivesApplied: a.directivesApplied}
}

func (a *agent) logCompletion(answer string, iterations int, mode string) {
	elapsed := clock.Since(a.start).Milliseconds()
	var tools []string
	var toolsMS, llmMS int64
	for _, t := range a.toolSummary {
		tools = append(tools, fmt.Sprintf("%s(%s)=%dms/%dc", t.tool, t.inputSummary, t.durationMS, t.outputChars))
		toolsMS += t.durationMS
	}
	var calls []string
	for _, c := range a.llmTrace {
		calls = append(calls, fmt.Sprintf("%s=%dms", c.Scope, c.DurationMS))
		llmMS += c.DurationMS
	}
	join := func(l []string) string {
		if len(l) == 0 {
			return "none"
		}
		return strings.Join(l, ", ")
	}
	a.logf(slog.LevelInfo, "%s | query_length=%d | iterations=%d | llm=[%s] (%dms) | tools=[%s] (%dms) | other=%dms | "+
		"tokens=in:%d,out:%d | answer_length=%d | total=%dms", mode, pyfmt.Len(a.p.Query), iterations, join(calls),
		llmMS, join(tools), toolsMS, elapsed-llmMS-toolsMS, a.usage.InputTokens, a.usage.OutputTokens, pyfmt.Len(answer), elapsed)
	a.logf(slog.LevelDebug, "query preview: %s | answer preview: %s", pyval.Repr(pyfmt.Slice(a.p.Query, 0, 50)), pyval.Repr(pyfmt.Slice(answer, 0, 100)))
}

// logInterrupted is the completion line of a run a timeout or cancel ended: the trace so far,
// counting the agent turns that completed.
func (a *agent) logInterrupted() {
	turns := 0
	for _, c := range a.llmTrace {
		if strings.HasPrefix(c.Scope, "agent_") && !strings.HasSuffix(c.Scope, "_err") {
			turns++
		}
	}
	a.logCompletion("", turns, "interrupted")
}

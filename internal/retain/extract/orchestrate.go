package extract

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	prompts "github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/retain/scan"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// Caller is the retain LLM as extraction calls it (*llm.Provider).
type Caller interface {
	Call(ctx context.Context, r llm.Request) (llm.Result, error)
}

// Settings are the resolved bank configuration one extraction pass runs under.
type Settings struct {
	Config
	Prompt                 prompts.Config
	ChunkSize              int
	StructuredChunkSize    *int
	MaxAttachmentsPerChunk int
	// MaxRetries is retain_llm_max_retries, else llm_max_retries: the re-asks after the first call.
	MaxRetries          int
	InitialBackoff      float64
	MaxBackoff          float64
	Temperature         *float64
	StrictSchema        bool
	MaxCompletionTokens int
	// BatchEnabled sends the chunks through the provider's Batch API, asked for its state every BatchPollInterval.
	BatchEnabled      bool
	BatchPollInterval time.Duration
	// Chunking is retain_chunking: "fixed", or "scan" (package scan).
	Chunking string
	// ChunkContextTokens is retain_chunk_context_tokens: the neighbours' share, 0 for none.
	ChunkContextTokens int
	Tokens             *tokenizer.Encoding
}

// Extractor runs fact extraction against one retain LLM. Provider and Model name it in error texts.
type Extractor struct {
	LLM      Caller
	Provider string
	Model    string
	Settings Settings
	// Attachments resolves placeholders in what a chunk's call shows; nil sends them as text.
	Attachments attachments.Source
	// Vision answers the calls that carry attachments.
	Vision *llm.Provider
	// Operation keeps the state of batches; nil when no queued operation runs the retain.
	Operation Operation
}

// Result is one extraction pass: facts in chunk order, one entry per chunk, summed usage.
type Result struct {
	Facts  []ExtractedFact
	Chunks []ChunkMetadata
	Usage  llm.TokenUsage
}

// Error is a Python exception raised by extraction itself; Err is its __cause__.
type Error struct {
	Class string
	Msg   string
	Err   error
}

func (e *Error) Error() string   { return e.Msg }
func (e *Error) Unwrap() error   { return e.Err }
func (e *Error) PyClass() string { return e.Class }

func runtimeError(msg string) error { return &Error{Class: "RuntimeError", Msg: msg} }

// pyOuter is the outermost link that stands for a Python exception.
func pyOuter(err error) error {
	for e := err; e != nil; e = errors.Unwrap(e) {
		switch e.(type) {
		case llm.PyClasser, *pyval.Exception:
			return e
		}
	}
	return err
}

// PyClassName is type(err).__name__ of the exception err stands for.
func PyClassName(err error) string {
	switch e := pyOuter(err).(type) {
	case *pyval.Exception:
		return e.Class
	case llm.PyClasser:
		return e.PyClass()
	}
	return "Exception"
}

func pyStrSlice(v any, n int) string { return pyfmt.Slice(pyStr(v), 0, n) }

type prepared struct {
	prompt prompts.ExtractionPrompt
	schema *jsonschema.Schema
}

func (x *Extractor) prepare() (*prepared, error) {
	ep, err := prompts.BuildExtractionPrompt(x.Settings.Prompt)
	if err != nil {
		return nil, err
	}
	labels, err := entitylabels.Parse(x.Settings.Prompt.EntityLabels)
	if err != nil {
		return nil, err
	}
	schema, err := jsonschema.Retain(jsonschema.RetainConfig{
		Mode:                  x.Settings.Prompt.ExtractionMode,
		CausalLinks:           x.Settings.Prompt.ExtractCausalLinks,
		StringPattern:         x.Settings.Prompt.SupportsStringPattern,
		OptionalDimensions:    x.Settings.Prompt.OptionalFactDimensions,
		EntityLabels:          labels,
		EntitiesAllowFreeForm: x.Settings.Prompt.EntitiesAllowFreeForm,
	})
	if err != nil {
		return nil, err
	}
	return &prepared{prompt: ep, schema: schema}, nil
}

// chunkInput is what one chunk's extraction call knows besides its text; total 0 is unknown.
type chunkInput struct {
	index, total  int
	content       Content
	metadata      []prompts.MetadataItem
	before, after string
}

var tokenLimitKeywords = []string{"max_tokens", "max_completion_tokens", "maximum context", "token limit", "context length"}

func isOpenAIBadRequest(err error) bool {
	se, ok := pyOuter(err).(*llm.StatusError)
	return PyClassName(err) == "BadRequestError" && (!ok || se.SDK == "")
}

func (x *Extractor) badRequest(err error) error {
	lower := pyfmt.Lower(err.Error())
	for _, k := range tokenLimitKeywords {
		if strings.Contains(lower, k) {
			s := x.Settings
			return &Error{Class: "ValueError", Err: err, Msg: fmt.Sprintf("Model does not support the required output token limit.\n\n"+
				"The model '%s' (provider: %s) failed with: %s\n\n"+
				"You have two options to fix this:\n"+
				"  1. Use a different model that supports at least %d output tokens\n"+
				"  2. Decrease HINDSIGHT_API_RETAIN_MAX_COMPLETION_TOKENS to a value your model supports\n"+
				"     (current value: %d, must be > RETAIN_CHUNK_SIZE=%d)",
				x.Model, x.Provider, err.Error(), s.MaxCompletionTokens, s.MaxCompletionTokens, s.ChunkSize)}
		}
	}
	return err
}

// fromChunk is one chunk's extraction: the call, the lenient parse, and the re-asks for a reply
// without a facts envelope or with mostly malformed facts.
func (x *Extractor) fromChunk(ctx context.Context, p *prepared, text string, in chunkInput) ([]Fact, llm.TokenUsage, error) {
	var usage llm.TokenUsage
	ch := prompts.Chunk{Text: text, Index: in.index, Total: in.total, Context: in.content.Context, Metadata: in.metadata,
		AgentName: in.content.AgentName, ContextBefore: in.before, ContextAfter: in.after}
	if in.content.EventDate != nil {
		ch.EventDate = &in.content.EventDate.DateTime
	}
	parts, err := prompts.BuildChunkPromptParts(x.Settings.Prompt, ch, &p.prompt)
	if err != nil {
		return nil, usage, err
	}
	user := llm.Message{Role: "user", Content: parts.UserMessage}
	if ids := attachments.PlaceholderIDs(parts.UserMessage); x.Attachments != nil && ids != nil {
		loaded, err := x.Attachments.Load(ctx, ids)
		if err != nil {
			return nil, usage, err
		}
		user.Parts = attachments.PromptParts(parts.UserMessage, loaded)
		seeing := *x
		seeing.LLM, seeing.Provider, seeing.Model = x.Vision, x.Vision.Name, x.Vision.Model
		x = &seeing
		ctx = llm.WithSafetySettings(ctx, nil)
	}
	s := x.Settings
	outer := s.MaxRetries + 1
	expected := parts.Schema.FactKeys()
	var hint *string
	var refused any
	for attempt := 0; attempt < outer; attempt++ {
		messages := []llm.Message{{Role: "system", Content: parts.SystemPrompt}, user}
		if hint != nil {
			if messages, err = llm.ReaskMessages(messages, refused, *hint); err != nil {
				return nil, usage, err
			}
		}
		ib, mb, strict, maxTokens := s.InitialBackoff, s.MaxBackoff, s.StrictSchema, s.MaxCompletionTokens
		res, err := x.LLM.Call(ctx, llm.Request{
			Messages: messages, ResponseFormat: p.schema, Scope: "retain_extract_facts", Temperature: s.Temperature,
			StrictSchema: &strict, MaxCompletionTokens: &maxTokens, InitialBackoff: &ib, MaxBackoff: &mb, SkipValidation: true, CacheSystem: true,
			AcceptReply: func(r llm.Result) bool { return CoerceFactResponse(r.Content) != nil },
		})
		if err != nil {
			if isOpenAIBadRequest(err) {
				return nil, usage, x.badRequest(err)
			}
			return nil, usage, err
		}
		usage = usage.Add(res.Usage)
		envelope := CoerceFactResponse(res.Content)
		if envelope == nil {
			if attempt < outer-1 {
				h := prompts.EnvelopeCorrection
				hint, refused = &h, res.Content
				continue
			}
			return nil, usage, runtimeError(fmt.Sprintf("Fact extraction failed: LLM reply had no top-level 'facts' list after %d "+
				"attempts (%s). Raw: %s", outer, pyval.TypeName(res.Content), pyStrSlice(res.Content, 500)))
		}
		rawValue, _ := envelope.Get("facts")
		raw, _ := rawValue.([]any)
		pr, err := ParseFacts(raw, ParseOptions{
			Mode: s.Mode, Causal: s.CausalLinks, EventDate: in.content.EventDate,
			EntityLabels: s.EntityLabels, AllowFreeForm: s.EntitiesAllowFreeForm, ExpectedKeys: expected,
		})
		if err != nil {
			return nil, usage, err
		}
		if pr.Malformed && float64(len(pr.Facts)) < float64(len(raw))*0.8 && attempt < outer-1 {
			hint = nil
			if h, ok := prompts.ShapeRepairMessage(pr.Unreadable, len(raw), pr.DriftedKeys, expected); ok {
				hint = &h
			}
			refused = envelope
			continue
		}
		if pr.Malformed && len(pr.Facts) == 0 {
			observed, required := "", ""
			if len(pr.DriftedKeys) > 0 {
				observed = " The model's facts used these keys outside the schema: " + strings.Join(pr.DriftedKeys, ", ") + "."
			}
			if len(expected) > 0 {
				required = " The schema allows: " + strings.Join(expected, ", ") + "."
			}
			return nil, usage, runtimeError(fmt.Sprintf("Fact extraction failed: all %d facts returned by the LLM were "+
				"unusable after %d attempts (wrong shape or missing required fields).%s%s "+
				"Model '%s' may not honour the extraction schema — consider enabling "+
				"HINDSIGHT_API_LLM_STRICT_SCHEMA_RETAIN or using a model with strict schema support. "+
				"If the endpoint is an OpenAI-compatible relay, check that it forwards "+
				"response_format AND the system message: this call sent %d input tokens in total.",
				len(raw), outer, observed, required, x.Model, usage.InputTokens))
		}
		return pr.Facts, usage, nil
	}
	return nil, usage, runtimeError(fmt.Sprintf("Fact extraction failed after %d attempts: LLM did not return valid JSON", outer))
}

type chunkOutcome struct {
	facts []Fact
	usage llm.TokenUsage
	err   error
}

// withAutoSplit is fromChunk that, when the reply overflowed the output cap, splits the chunk in
// two and extracts both halves concurrently: facts of the first half, then the second. When a
// half fails, the error that came first fails the chunk.
func (x *Extractor) withAutoSplit(ctx context.Context, p *prepared, text string, in chunkInput) ([]Fact, llm.TokenUsage, error) {
	facts, usage, err := x.fromChunk(ctx, p, text, in)
	if _, tooLong := pyOuter(err).(*llm.OutputTooLongError); !tooLong {
		return facts, usage, err
	}
	first, second, ok := chunking.SplitChunkForOutputRetry(text)
	if !ok {
		return nil, llm.TokenUsage{}, runtimeError(fmt.Sprintf("Fact extraction failed: the LLM reply for chunk %s "+
			"(%d chars) exceeded the output token limit and the chunk is too small "+
			"to split further. The model may be producing a runaway reply.", prompts.ChunkPlace(in.index, in.total), pyfmt.Len(text)))
	}
	halves := [2]chunkOutcome{}
	failed := make(chan error, 2)
	var wg sync.WaitGroup
	for i, half := range [2]string{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, u, err := x.withAutoSplit(ctx, p, half, in)
			halves[i] = chunkOutcome{f, u, err}
			if err != nil {
				failed <- err
			}
		}()
	}
	wg.Wait()
	close(failed)
	if err := <-failed; err != nil {
		return nil, llm.TokenUsage{}, err
	}
	var all []Fact
	var total llm.TokenUsage
	for _, h := range halves {
		start := len(all)
		for _, f := range h.facts {
			f.CausalRelations = ConvertCausalRelations(f.CausalRelations, start, len(h.facts))
			all = append(all, f)
		}
		total = total.Add(h.usage)
	}
	return all, total, nil
}

func metadataItems(m *pyjson.OrderedMap) []prompts.MetadataItem {
	if m == nil || m.Len() == 0 {
		return nil
	}
	out := make([]prompts.MetadataItem, 0, m.Len())
	for k, v := range m.All() {
		out = append(out, prompts.MetadataItem{Key: k, Value: pyStr(v)})
	}
	return out
}

func (x *Extractor) chunkText(text string) []string {
	n := x.Settings.MaxAttachmentsPerChunk
	return chunking.ChunkText(text, x.Settings.ChunkSize, chunking.Options{
		StructuredChunkSize: x.Settings.StructuredChunkSize, MaxAttachmentsPerChunk: &n,
	})
}

// fromText extracts one content: its chunks concurrently, all awaited; any failed chunk fails the
// content with an error classified over every failed chunk.
func (x *Extractor) fromText(ctx context.Context, p *prepared, c Content) (ContentResult, llm.TokenUsage, error) {
	if l, ok := x.LLM.(*llm.Provider); ok {
		if m := l.RouteFor(c.Metadata); m != l {
			routed := *x
			routed.LLM, routed.Provider, routed.Model = m, m.Name, m.Model
			x = &routed
		}
	}
	chunks := x.chunkText(c.Content)
	meta := metadataItems(c.Metadata)
	out := make([]chunkOutcome, len(chunks))
	neighbours := x.chunkNeighbours(chunks, c.ContextBefore, c.ContextAfter)
	var wg sync.WaitGroup
	for i, text := range chunks {
		in := chunkInput{content: c, metadata: meta, before: neighbours[i][0], after: neighbours[i][1]}
		in.index, in.total = chunkLabel(c, i, len(chunks))
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, u, err := x.withAutoSplit(ctx, p, text, in)
			out[i] = chunkOutcome{f, u, err}
		}()
	}
	wg.Wait()
	var res ContentResult
	var usage llm.TokenUsage
	type failure struct {
		idx int
		err error
	}
	var failures []failure
	for i, o := range out {
		if o.err != nil {
			failures = append(failures, failure{i, o.err})
			continue
		}
		res.Facts = append(res.Facts, o.facts...)
		res.Chunks = append(res.Chunks, ChunkResult{Text: chunks[i], FactCount: len(o.facts)})
		usage = usage.Add(o.usage)
	}
	if len(failures) == 0 {
		return res, usage, nil
	}
	errs := make([]error, len(failures))
	summary := make([]string, 0, 5)
	for i, f := range failures {
		errs[i] = f.err
		if i < 5 {
			summary = append(summary, fmt.Sprintf("chunk %d: %s: %s", f.idx, PyClassName(f.err), f.err.Error()))
		}
	}
	return ContentResult{}, usage, classifyChunkFailures(errs, len(chunks), strings.Join(summary, ", "))
}

// chunkLabel is the place of chunk i of n in its document; total 0 is unknown.
func chunkLabel(c Content, i, n int) (index, total int) {
	switch {
	case c.DocumentChunkIndex == nil:
		return i, n
	case c.DocumentChunkCount == nil:
		return *c.DocumentChunkIndex, 0
	}
	return *c.DocumentChunkIndex, *c.DocumentChunkCount
}

func classifyChunkFailures(errs []error, total int, summary string) error {
	var quota []*llm.RateLimitResetError
	var policy, auth []error
	for _, err := range errs {
		switch e := pyOuter(err).(type) {
		case *llm.RateLimitResetError:
			quota = append(quota, e)
		case *llm.ContentPolicyError:
			policy = append(policy, err)
		}
		if c, ok := llm.StatusCodeOf(err); ok && (c == 401 || c == 403) {
			auth = append(auth, err)
		}
	}
	n := len(errs)
	if len(quota) > 0 && len(quota) == n {
		retryAt := quota[0].RetryAt
		for _, q := range quota[1:] {
			if q.RetryAt.After(retryAt) {
				retryAt = q.RetryAt
			}
		}
		return &llm.RateLimitResetError{RetryAt: retryAt, Msg: fmt.Sprintf("Fact extraction deferred by provider quota: "+
			"%d/%d chunks failed. First failures: %s. Provider detail: %s", n, total, summary, quota[0].Error())}
	}
	if len(policy) > 0 {
		return &llm.ContentPolicyError{Err: policy[0], Msg: fmt.Sprintf("Fact extraction refused by provider content policy: "+
			"%d of %d failed chunks (%d total) were refused; retrying cannot succeed. First failures: %s",
			len(policy), n, total, summary)}
	}
	if len(auth) > 0 {
		return &llm.AuthError{Err: auth[0], Msg: fmt.Sprintf("Fact extraction rejected by provider authentication: "+
			"%d of %d failed chunks (%d total) got HTTP 401/403; retrying with the same credentials cannot succeed. "+
			"First failures: %s", len(auth), n, total, summary)}
	}
	return runtimeError(fmt.Sprintf("Fact extraction failed: %d/%d chunks failed. First failures: %s", n, total, summary))
}

// FromContents extracts facts from every content concurrently. The first failed content, in
// content order, fails the pass; the chunks mode makes no LLM call.
func (x *Extractor) FromContents(ctx context.Context, contents []Content) (Result, error) {
	if len(contents) == 0 {
		return Result{}, nil
	}
	if x.Settings.Mode == "chunks" {
		facts, chunks, err := ExtractFactsChunks(contents, func(t string) ([]string, error) { return x.chunkText(t), nil })
		return Result{Facts: facts, Chunks: chunks}, err
	}
	if scan.Applies(x.Settings.Chunking, x.Settings.Mode, x.Settings.BatchEnabled) {
		return x.fromContentsScan(ctx, contents)
	}
	if x.Settings.BatchEnabled {
		return x.fromContentsBatch(ctx, contents)
	}
	p, err := x.prepare()
	if err != nil {
		return Result{}, err
	}
	results := make([]ContentResult, len(contents))
	usages := make([]llm.TokenUsage, len(contents))
	errs := make([]error, len(contents))
	var wg sync.WaitGroup
	for i, c := range contents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], usages[i], errs[i] = x.fromText(ctx, p, c)
		}()
	}
	wg.Wait()
	var usage llm.TokenUsage
	for i, err := range errs {
		if err != nil {
			return Result{}, err
		}
		usage = usage.Add(usages[i])
	}
	facts, chunks, err := Assemble(contents, results, x.Settings.Config)
	if err != nil {
		return Result{}, err
	}
	return Result{Facts: facts, Chunks: chunks, Usage: usage}, nil
}

// chunkNeighbours are each chunk's trimmed neighbours: the text's own chunks, and at the ends
// before and after, what surrounds the text.
func (x *Extractor) chunkNeighbours(chunks []string, before, after string) [][2]string {
	out := make([][2]string, len(chunks))
	for i := range chunks {
		b, a := before, after
		if i > 0 {
			b = chunks[i-1]
		}
		if i+1 < len(chunks) {
			a = chunks[i+1]
		}
		out[i][0], out[i][1] = x.neighbourContext(b, a)
	}
	return out
}

// neighbourContext trims the neighbours to ChunkContextTokens each: the end of before and the
// start of after.
func (x *Extractor) neighbourContext(before, after string) (string, string) {
	limit := x.Settings.ChunkContextTokens
	if limit <= 0 {
		return "", ""
	}
	enc := x.Settings.Tokens
	head := ""
	if total := enc.Count(before); total > limit {
		head = enc.Truncate(before, total-limit).Text
	}
	return pyfmt.Slice(before, pyfmt.Len(head), pyfmt.Len(before)), enc.Truncate(after, limit).Text
}

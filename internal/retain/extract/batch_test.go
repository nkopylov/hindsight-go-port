package extract

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// batchImpl serves batches with fixed replies; statuses are given out one per poll, the last one repeated.
type batchImpl struct {
	llm.Interface
	account   string
	statuses  []llm.BatchStatus
	replies   []llm.BatchResult
	submitted [][]llm.BatchRequest
	polled    []string
	reasoning bool
	pollErrs  []error // of the first polls
}

func (b *batchImpl) BatchDropsTemperature() bool { return b.reasoning }

func (b *batchImpl) SupportsBatch() bool  { return b.account != "" }
func (b *batchImpl) BatchAccount() string { return b.account }
func (b *batchImpl) SubmitBatch(_ context.Context, r []llm.BatchRequest) (string, error) {
	b.submitted = append(b.submitted, r)
	return fmt.Sprintf("%s-%d", b.account, len(b.submitted)), nil
}

func (b *batchImpl) BatchStatus(_ context.Context, id string) (llm.BatchStatus, error) {
	b.polled = append(b.polled, id)
	if n := len(b.polled); n <= len(b.pollErrs) && b.pollErrs[n-1] != nil {
		return llm.BatchStatus{}, b.pollErrs[n-1]
	}
	if len(b.statuses) == 0 {
		return llm.BatchStatus{Status: "completed"}, nil
	}
	return b.statuses[min(len(b.polled), len(b.statuses))-1], nil
}
func (b *batchImpl) BatchResults(context.Context, string) ([]llm.BatchResult, error) {
	return b.replies, nil
}

type memoryOperation struct {
	batches map[string]*pyjson.OrderedMap
	errors  []operations.RetainExtractionErrors
}

func (o *memoryOperation) Batch(_ context.Context, key string) (*pyjson.OrderedMap, error) {
	return o.batches[key], nil
}
func (o *memoryOperation) SaveBatch(_ context.Context, key string, state *pyjson.OrderedMap) error {
	o.batches[key] = state
	return nil
}
func (o *memoryOperation) ForgetBatch(_ context.Context, key string) error {
	delete(o.batches, key)
	return nil
}
func (o *memoryOperation) SaveExtractionErrors(_ context.Context, e operations.RetainExtractionErrors) error {
	o.errors = append(o.errors, e)
	return nil
}

func reply(id, text string) llm.BatchResult {
	return llm.BatchResult{CustomID: id, Content: &text, Usage: llm.TokenUsage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15, CachedTokens: 2, ThoughtsTokens: 1}}
}

func factReply(id, what string) llm.BatchResult {
	return reply(id, `{"facts": [{"what": "`+what+`", "fact_type": "world", "fact_kind": "conversation"}]}`)
}

func batchExtractor(t *testing.T, provider *llm.Provider, env map[string]string) (*Extractor, *memoryOperation) {
	t.Helper()
	all := map[string]string{"HINDSIGHT_API_RETAIN_BATCH_ENABLED": "true"}
	for k, v := range env {
		all[k] = v
	}
	s := settingsForEnv(t, all)
	s.BatchPollInterval = time.Millisecond
	op := &memoryOperation{batches: map[string]*pyjson.OrderedMap{}}
	return &Extractor{LLM: provider, Provider: provider.Name, Model: provider.Model, Settings: s, Operation: op}, op
}

func twoContents() []Content {
	return []Content{{Content: "Alice is an engineer.", Metadata: pyjson.NewOrderedMap()}, {Content: "Bob joined.", Metadata: pyjson.NewOrderedMap()}}
}

func TestBatchFlow(t *testing.T) {
	impl := &batchImpl{account: "a", statuses: []llm.BatchStatus{{Status: "in_progress"}, {Status: "completed"}},
		replies: []llm.BatchResult{factReply("chunk_1", "Bob"), reply("chunk_0", "```json\n[{\"what\": \"Alice \x00\"}]\n```")}}
	x, op := batchExtractor(t, &llm.Provider{Name: "openai", Model: "m", Impl: impl}, nil)
	r, err := x.FromContents(context.Background(), twoContents())
	if err != nil {
		t.Fatal(err)
	}
	if got := factTexts(r); len(got) != 2 || !strings.HasPrefix(got[0], "Alice") || got[1] != "Bob" {
		t.Errorf("facts %q", got)
	}
	if want := (llm.TokenUsage{InputTokens: 20, OutputTokens: 10, TotalTokens: 30, CachedTokens: 4, ThoughtsTokens: 2}); r.Usage != want {
		t.Errorf("usage %+v", r.Usage)
	}
	if len(impl.submitted) != 1 || len(impl.submitted[0]) != 2 || len(impl.polled) != 2 || len(op.batches) != 1 || op.errors != nil {
		t.Errorf("%d submitted, %d polls, %v, %v", len(impl.submitted), len(impl.polled), op.batches, op.errors)
	}
	for _, state := range op.batches {
		if s, _ := pyjson.Dumps(state, pyjson.Options{}); s != `{"batch_id": "a-1", "batch_provider": "openai", "batch_account": "a", "chunk_count": 2}` {
			t.Errorf("state %s", s)
		}
	}
}

func TestBatchReplyErrors(t *testing.T) {
	cases := map[string]struct {
		replies []llm.BatchResult
		facts   int
		errors  []string
	}{
		"error first": {[]llm.BatchResult{{CustomID: "chunk_0", Error: "server_error"}, factReply("chunk_0", "A"), factReply("chunk_1", "B"), factReply("chunk_99", "C")}, 1, []string{"chunk_99: provider returned a result for a request that was never sent", "chunk_0: provider returned 2 results for this request"}},
		"missing":     {[]llm.BatchResult{factReply("chunk_1", "B")}, 1, []string{"chunk_0: missing batch result"}},
		"failed":      {[]llm.BatchResult{{CustomID: "chunk_0", Error: "server_error"}, {CustomID: "chunk_1"}}, 0, []string{"chunk_0: server_error", "chunk_1: no content in response"}},
		"not an object": {[]llm.BatchResult{reply("chunk_0", `["x"]`), reply("chunk_1", `{"answer": 1}`)}, 0,
			[]string{"chunk_0: LLM reply had no top-level 'facts' list (list)", "chunk_1: LLM reply had no top-level 'facts' list (dict)"}},
		"drifted": {[]llm.BatchResult{reply("chunk_0", `{"facts": [{"statement": "x", "certainty": 1}, "text", {"what": "kept"}]}`), reply("chunk_1", `{"facts": []}`)}, 1,
			[]string{"chunk_0: fact 0 has no 'what'/'factual_core'/'text' field; keys present: certainty, statement"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			x, op := batchExtractor(t, &llm.Provider{Name: "openai", Impl: &batchImpl{account: "a", replies: c.replies}}, nil)
			r, err := x.FromContents(context.Background(), twoContents())
			if err != nil || len(r.Facts) != c.facts || len(r.Chunks) != 2 {
				t.Fatalf("%v, facts %q, %d chunks", err, factTexts(r), len(r.Chunks))
			}
			if len(op.errors) != 1 || op.errors[0].Count != int64(len(c.errors)) || !reflect.DeepEqual(op.errors[0].Sample, c.errors) {
				t.Errorf("errors %+v, want %q", op.errors, c.errors)
			}
		})
	}
}

func TestBatchFailure(t *testing.T) {
	impl := &batchImpl{account: "a", statuses: []llm.BatchStatus{{Status: "expired"}, {Status: "completed"}}, replies: []llm.BatchResult{factReply("chunk_0", "A"), factReply("chunk_1", "B")}}
	x, op := batchExtractor(t, &llm.Provider{Name: "openai", Impl: impl}, nil)
	_, err := x.FromContents(context.Background(), twoContents())
	if err == nil || err.Error() != "Batch a-1 failed with status expired: Unknown error" || PyClassName(err) != "RuntimeError" {
		t.Fatalf("%v", err)
	}
	if len(op.batches) != 0 {
		t.Errorf("the failed batch is kept: %v", op.batches)
	}
	if r, err := x.FromContents(context.Background(), twoContents()); err != nil || len(r.Facts) != 2 || len(impl.submitted) != 2 {
		t.Errorf("retry: %v, %d facts, %d submitted", err, len(r.Facts), len(impl.submitted))
	}
}

// A stopped worker leaves its batch running; the next attempt polls it, and another chunk of the operation does not.
func TestBatchResume(t *testing.T) {
	impl := &batchImpl{account: "a", statuses: []llm.BatchStatus{{Status: "in_progress"}}, replies: []llm.BatchResult{factReply("chunk_0", "A"), factReply("chunk_1", "B")}}
	x, _ := batchExtractor(t, &llm.Provider{Name: "openai", Impl: impl}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := x.FromContents(ctx, twoContents()); err == nil {
		t.Fatal("the cancelled run ended")
	}
	impl.statuses, impl.polled = nil, nil
	if r, err := x.FromContents(context.Background(), twoContents()); err != nil || len(r.Facts) != 2 || len(impl.submitted) != 1 || impl.polled[0] != "a-1" {
		t.Fatalf("%v, %d facts, %d submitted, polled %q", err, len(r.Facts), len(impl.submitted), impl.polled)
	}
	impl.replies = impl.replies[:1]
	other := []Content{{Content: "Carol left.", Metadata: pyjson.NewOrderedMap()}}
	if _, err := x.FromContents(context.Background(), other); err != nil || len(impl.submitted) != 2 {
		t.Errorf("another chunk: %v, %d submitted", err, len(impl.submitted))
	}
}

func TestBatchPollFails(t *testing.T) {
	timeout, busy, gone := &llm.TransportError{Class: "APITimeoutError", Msg: "Request timed out."}, &llm.StatusError{Status: 503}, &llm.StatusError{Status: 404}
	run := func(errs ...error) (*batchImpl, *memoryOperation, error) {
		impl := &batchImpl{account: "a", pollErrs: errs, replies: []llm.BatchResult{factReply("chunk_0", "A"), factReply("chunk_1", "B")}}
		x, op := batchExtractor(t, &llm.Provider{Name: "openai", Impl: impl}, nil)
		_, err := x.FromContents(context.Background(), twoContents())
		return impl, op, err
	}
	if impl, _, err := run(timeout, busy, timeout); err != nil || len(impl.polled) != 4 || len(impl.submitted) != 1 {
		t.Errorf("three failed polls: %v, %d polls, %d submitted", err, len(impl.polled), len(impl.submitted))
	}
	if impl, op, err := run(gone); err == nil || len(impl.polled) != 1 || len(op.batches) != 1 {
		t.Errorf("an unknown batch: %v, %d polls, kept %v", err, len(impl.polled), op.batches)
	}
	down := slices.Repeat([]error{timeout}, 50)
	if impl, op, err := run(down...); !errors.Is(err, timeout) || len(impl.polled) != maxFailedPolls || len(op.batches) != 1 {
		t.Errorf("a provider that is down: %v, %d polls, kept %v", err, len(impl.polled), op.batches)
	}
	if _, _, err := run(append(append(slices.Clone(down[:maxFailedPolls-1]), nil), down[:maxFailedPolls-1]...)...); err != nil {
		t.Errorf("an answer between the failures: %v", err)
	}
}

func TestBatchChain(t *testing.T) {
	member := func(name, account, model string) *llm.Provider {
		return &llm.Provider{Name: name, Model: model, Impl: &batchImpl{account: account, replies: []llm.BatchResult{factReply("chunk_0", "A"), factReply("chunk_1", "B")}}}
	}
	chainOf := func(mode string, members ...*llm.Provider) *llm.Provider {
		c, err := llm.NewChain(members, config.LLMStrategy{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first, second, third := member("openrouter", "", "m1"), member("openai", "x", "m2"), member("openai", "y", "m3")
	x, op := batchExtractor(t, chainOf(config.LLMFailover, first, second, third), nil)
	if _, err := x.FromContents(context.Background(), twoContents()); err != nil {
		t.Fatal(err)
	}
	sent := second.Impl.(*batchImpl).submitted
	if len(sent) != 1 || get(sent[0][0].Body, "model") != "m2" || third.Impl.(*batchImpl).submitted != nil {
		t.Fatalf("submitted %v", sent)
	}

	x.LLM = chainOf(config.LLMFailover, third, second)
	if _, err := x.FromContents(context.Background(), twoContents()); err != nil || len(second.Impl.(*batchImpl).polled) != 2 || third.Impl.(*batchImpl).polled != nil {
		t.Errorf("after a reorder: %v, polled %v", err, second.Impl.(*batchImpl).polled)
	}

	x.LLM = chainOf(config.LLMFailover, first, third)
	_, err := x.FromContents(context.Background(), twoContents())
	if err == nil || !strings.HasPrefix(err.Error(), "Cannot resume batch x-1: it was submitted by the LLM member 'x', which") || len(op.batches) != 1 {
		t.Errorf("without its member: %v, kept %v", err, op.batches)
	}

	x, _ = batchExtractor(t, chainOf(config.LLMFailover, first, first), nil)
	if _, err = x.FromContents(context.Background(), twoContents()); err == nil || !strings.HasPrefix(err.Error(), "retain_batch_enabled=True but provider") {
		t.Errorf("no member: %v", err)
	}
	for want, p := range map[string]*llm.Provider{
		"": second,
		"the retain LLM provider 'openrouter' does not support the batch API":                   first,
		"no member of the retain LLM chain ('openrouter', 'openrouter') supports the batch API": chainOf(config.LLMFailover, first, first),
		"is not compatible with the 'metadata' LLM strategy":                                    chainOf(config.LLMMetadata, first, second),
	} {
		if err := p.CheckBatch(); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("check %q: %v", want, err)
		}
	}
}

func TestBatchRequestBody(t *testing.T) {
	impl := &batchImpl{account: "a", replies: []llm.BatchResult{reply("chunk_0", `{"facts": []}`), reply("chunk_1", `{"facts": []}`)}}
	x, _ := batchExtractor(t, &llm.Provider{Name: "openai", Model: "m", Impl: impl}, map[string]string{"HINDSIGHT_API_LLM_STRICT_SCHEMA": "true"})
	contents := twoContents()
	index, count := 2, 5
	contents[0].DocumentChunkIndex, contents[0].DocumentChunkCount = &index, &count
	if _, err := x.FromContents(context.Background(), contents); err != nil {
		t.Fatal(err)
	}
	for i, label := range []string{"Chunk: 3/5", "Chunk: 1/1"} {
		r := impl.submitted[0][i]
		user, _ := get(get(r.Body, "messages").([]any)[1], "content").(string)
		format := get(get(r.Body, "response_format"), "json_schema")
		if r.CustomID != fmt.Sprintf("chunk_%d", i) || !strings.Contains(user, label) || get(format, "strict") != true || get(format, "name") != "facts" {
			t.Errorf("request %s: %s", r.CustomID, user)
		}
	}
}

func get(v any, key string) any {
	m, _ := v.(*pyjson.OrderedMap)
	if m == nil {
		return nil
	}
	x, _ := m.Get(key)
	return x
}

// OpenAI's reasoning models refuse a temperature, and then every request of the batch fails.
func TestBatchTemperature(t *testing.T) {
	for _, reasoning := range []bool{false, true} {
		impl := &batchImpl{account: "a", reasoning: reasoning, replies: []llm.BatchResult{factReply("chunk_0", "A"), factReply("chunk_1", "B")}}
		x, _ := batchExtractor(t, &llm.Provider{Name: "openai", Model: "m", Impl: impl}, nil)
		if _, err := x.FromContents(context.Background(), twoContents()); err != nil {
			t.Fatal(err)
		}
		if got := get(impl.submitted[0][0].Body, "temperature"); (got == nil) != reasoning {
			t.Errorf("reasoning %v: temperature %v", reasoning, got)
		}
	}
}

// The same text on two given dates is two batches; the time of an attempt does not make a new one.
func TestBatchKeyDates(t *testing.T) {
	impl := &batchImpl{account: "a", replies: []llm.BatchResult{factReply("chunk_0", "A")}}
	x, _ := batchExtractor(t, &llm.Provider{Name: "openai", Impl: impl}, nil)
	submitted := func(day int, defaulted bool) int {
		t.Helper()
		date := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2024, Month: 6, Day: day, Aware: true}}
		c := []Content{{Content: "I ran today.", EventDate: &date, EventDateDefaulted: defaulted, Metadata: pyjson.NewOrderedMap()}}
		if _, err := x.FromContents(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		return len(impl.submitted)
	}
	for i, c := range []struct {
		day       int
		defaulted bool
		want      int
	}{{1, false, 1}, {2, false, 2}, {1, false, 2}, {3, true, 3}, {4, true, 3}} {
		if got := submitted(c.day, c.defaulted); got != c.want {
			t.Errorf("step %d: %d batches submitted, want %d", i, got, c.want)
		}
	}
}

package extract

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonparse"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	prompts "github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Operation keeps the batches of a queued retain in its result_metadata, so that a restarted worker goes on
// polling them instead of paying for new ones. A batch is found by the key of the chunks it was sent for:
// an operation has one batch per chunk of a document, and several documents.
type Operation interface {
	Batch(ctx context.Context, key string) (*pyjson.OrderedMap, error)
	SaveBatch(ctx context.Context, key string, state *pyjson.OrderedMap) error
	ForgetBatch(ctx context.Context, key string) error
	SaveExtractionErrors(ctx context.Context, e operations.RetainExtractionErrors) error
}

type batchChunk struct {
	text    string
	content int
}

// fromContentsBatch extracts every chunk of contents through one batch of the provider's Batch API.
func (x *Extractor) fromContentsBatch(ctx context.Context, contents []Content) (Result, error) {
	slog.InfoContext(ctx, fmt.Sprintf("Using Batch API for fact extraction (%d contents)", len(contents)))
	p, err := x.prepare()
	if err != nil {
		return Result{}, err
	}
	var chunks []batchChunk
	var users []string
	for ci, c := range contents {
		texts := x.chunkText(c.Content)
		neighbours := x.chunkNeighbours(texts, c.ContextBefore, c.ContextAfter)
		for i, text := range texts {
			ch := prompts.Chunk{Text: text, Context: c.Context, Metadata: metadataItems(c.Metadata),
				ContextBefore: neighbours[i][0], ContextAfter: neighbours[i][1]}
			ch.Index, ch.Total = chunkLabel(c, i, len(texts))
			if c.EventDate != nil {
				ch.EventDate = &c.EventDate.DateTime
			}
			parts, err := prompts.BuildChunkPromptParts(x.Settings.Prompt, ch, &p.prompt)
			if err != nil {
				return Result{}, err
			}
			chunks, users = append(chunks, batchChunk{text, ci}), append(users, parts.UserMessage)
		}
	}
	if len(chunks) == 0 {
		return Result{}, nil
	}

	key := batchKey(contents, chunks)
	provider, id, err := x.resumableBatch(ctx, key)
	if err != nil {
		return Result{}, err
	}
	batcher := provider.Impl.(llm.Batcher)
	var replies []llm.BatchResult
	if id != "" {
		slog.InfoContext(ctx, "Resuming existing batch: batch_id="+id+" (crash recovery)")
	} else {
		requests := make([]llm.BatchRequest, len(chunks))
		for i, user := range users {
			requests[i] = llm.BatchRequest{CustomID: customID(i), Body: x.batchBody(provider, p, user)}
		}
		if id, err = batcher.SubmitBatch(ctx, requests); err != nil {
			return Result{}, err
		}
		slog.InfoContext(ctx, fmt.Sprintf("Batch submitted: %s, polling every %.0fs", id, x.Settings.BatchPollInterval.Seconds()))
		if x.Operation != nil {
			state := object("batch_id", id, "batch_provider", provider.Name, "batch_account", batcher.BatchAccount(), "chunk_count", len(chunks))
			if err := x.Operation.SaveBatch(ctx, key, state); err != nil {
				return Result{}, err
			}
		}
	}
	if err = x.awaitBatch(ctx, batcher, id); err == nil {
		replies, err = batcher.BatchResults(ctx, id)
	}
	if err != nil {
		if c := PyClassName(err); x.Operation != nil && (c == "RuntimeError" || c == "ValueError") {
			// The batch itself failed: a retry of the operation needs a new one.
			if ferr := x.Operation.ForgetBatch(ctx, key); ferr != nil {
				return Result{}, errors.Join(err, ferr)
			}
		}
		return Result{}, err
	}
	return x.batchFacts(ctx, contents, chunks, replies)
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func customID(chunk int) string { return fmt.Sprintf("chunk_%d", chunk) }

// batchKey identifies the chunks of a batch over a restart, so a date that is only the time of the attempt is
// left out.
func batchKey(contents []Content, chunks []batchChunk) string {
	h := sha256.New()
	for _, ch := range chunks {
		c := contents[ch.content]
		index := 0
		if c.DocumentChunkIndex != nil {
			index = *c.DocumentChunkIndex
		}
		date := ""
		if c.EventDate != nil && !c.EventDateDefaulted {
			date = c.EventDate.Isoformat()
		}
		_, _ = fmt.Fprintf(h, "%d %q %q %q %q\n", index, date, c.Context, pyStr(c.Metadata), ch.text)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// resumableBatch is the provider that serves the batch and, when an earlier attempt submitted it, its id.
func (x *Extractor) resumableBatch(ctx context.Context, key string) (*llm.Provider, string, error) {
	var id, account string
	if x.Operation != nil {
		state, err := x.Operation.Batch(ctx, key)
		if err != nil {
			return nil, "", err
		}
		if state != nil {
			v, _ := state.Get("batch_id")
			id, _ = v.(string)
			v, _ = state.Get("batch_account")
			account, _ = v.(string)
		}
	}
	p, _ := x.LLM.(*llm.Provider)
	if p != nil {
		if member := p.BatchMember(account); member != nil {
			return member, id, nil
		}
	}
	if id != "" {
		return nil, "", runtimeError(fmt.Sprintf("Cannot resume batch %s: it was submitted by the LLM member '%s', which the retain LLM "+
			"configuration no longer serves batch from. Restore the LLM member (provider, base URL and API key) that submitted it, or "+
			"fail this operation and retain again.", id, account))
	}
	return nil, "", runtimeError(fmt.Sprintf("retain_batch_enabled=True but provider '%s' does not support the batch API. This should have "+
		"been caught at startup — check HINDSIGHT_API_RETAIN_BATCH_ENABLED and your LLM provider configuration.", x.Provider))
}

// batchBody is one chunk's OpenAI chat-completions body.
func (x *Extractor) batchBody(provider *llm.Provider, p *prepared, user string) *pyjson.OrderedMap {
	s := x.Settings
	body := object("model", provider.Model, "messages", []any{
		object("role", "system", "content", p.prompt.SystemPrompt), object("role", "user", "content", user)})
	drops, _ := provider.Impl.(interface{ BatchDropsTemperature() bool })
	if s.Temperature != nil && (drops == nil || !drops.BatchDropsTemperature()) {
		body.Set("temperature", *s.Temperature)
	}
	if s.MaxCompletionTokens != 0 {
		body.Set("max_completion_tokens", s.MaxCompletionTokens)
	}
	if t, ok := provider.Impl.(interface{ BatchServiceTier() string }); ok && t.BatchServiceTier() != "" {
		body.Set("service_tier", t.BatchServiceTier())
	}
	schema := p.schema.Provider()
	if s.StrictSchema {
		schema = p.schema.Strict()
	}
	body.Set("response_format", object("type", "json_schema",
		"json_schema", object("name", "facts", "schema", schema, "strict", s.StrictSchema)))
	return body
}

// maxFailedPolls is how many polls in a row may fail for a passing reason before the operation does.
const maxFailedPolls = 10

// awaitBatch polls until the batch is completed. It takes no LLM permit.
func (x *Extractor) awaitBatch(ctx context.Context, b llm.Batcher, id string) error {
	start, failed := clock.MonoNow(), 0
	for {
		s, err := b.BatchStatus(ctx, id)
		if err != nil {
			if failed++; ctx.Err() != nil || failed == maxFailedPolls || !llm.IsTransientRemoteError(err) {
				return err
			}
			slog.WarnContext(ctx, fmt.Sprintf("Batch %s: poll failed (%d in a row), asking again: %v", id, failed, err))
			s = llm.BatchStatus{}
		} else {
			failed = 0
			slog.InfoContext(ctx, fmt.Sprintf("Batch %s: status=%s, completed=%d/%d, elapsed=%.0fs", id, s.Status, s.Completed, s.Total,
				clock.Since(start).Seconds()))
		}
		switch s.Status {
		case "completed":
			return nil
		case "failed", "expired", "cancelled":
			if s.Error == "" {
				s.Error = "Unknown error"
			}
			return runtimeError(fmt.Sprintf("Batch %s failed with status %s: %s", id, s.Status, s.Error))
		}
		t := time.NewTimer(x.Settings.BatchPollInterval)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		}
	}
}

// batchFacts reads the replies like those of live calls, except that nothing can be asked again: a chunk or
// a fact that cannot be read is recorded on the operation and left out. Verbatim mode has no rules of its own here.
func (x *Extractor) batchFacts(ctx context.Context, contents []Content, chunks []batchChunk, replies []llm.BatchResult) (Result, error) {
	var failures operations.RetainExtractionErrors
	fail := func(id, msg string) {
		slog.WarnContext(ctx, id+": "+msg)
		failures.Add(id + ": " + msg)
	}
	byID := map[string][]llm.BatchResult{}
	var order []string
	for _, r := range replies {
		r.CustomID = llm.SanitizeText(r.CustomID)
		if byID[r.CustomID] == nil {
			order = append(order, r.CustomID)
		}
		byID[r.CustomID] = append(byID[r.CustomID], r)
	}
	known := map[string]bool{}
	for i := range chunks {
		known[customID(i)] = true
	}
	for _, id := range order {
		if !known[id] {
			fail(id, "provider returned a result for a request that was never sent")
		}
	}

	cfg := x.Settings.Config
	if cfg.Mode == "verbatim" {
		cfg.Mode = "concise"
	}
	results := make([]ContentResult, len(contents))
	var usage llm.TokenUsage
	for i, ch := range chunks {
		facts := []Fact{}
		raw, reason := batchReply(byID[customID(i)])
		if reason != "" {
			fail(customID(i), reason)
		} else {
			pr, err := ParseFacts(raw, ParseOptions{Mode: cfg.Mode, Causal: cfg.CausalLinks, EventDate: contents[ch.content].EventDate,
				EntityLabels: cfg.EntityLabels, AllowFreeForm: cfg.EntitiesAllowFreeForm})
			if err != nil {
				return Result{}, err
			}
			for _, d := range pr.Dropped {
				fail(customID(i), d)
			}
			facts = pr.Facts
			usage = usage.Add(byID[customID(i)][0].Usage)
		}
		r := &results[ch.content]
		r.Facts = append(r.Facts, facts...)
		r.Chunks = append(r.Chunks, ChunkResult{Text: ch.text, FactCount: len(facts)})
	}
	facts, metadata, err := Assemble(contents, results, cfg)
	if err != nil {
		return Result{}, err
	}
	if failures.Count > 0 && x.Operation != nil {
		if err := x.Operation.SaveExtractionErrors(ctx, failures); err != nil {
			return Result{}, err
		}
	}
	slog.InfoContext(ctx, fmt.Sprintf("Batch API extracted %d facts from %d chunks", len(facts), len(chunks)))
	return Result{Facts: facts, Chunks: metadata, Usage: usage}, nil
}

// batchReply is the facts list of a chunk's only reply, or why there is none.
func batchReply(replies []llm.BatchResult) (facts []any, reason string) {
	switch {
	case len(replies) > 1:
		return nil, fmt.Sprintf("provider returned %d results for this request", len(replies))
	case len(replies) == 0:
		return nil, "missing batch result"
	case replies[0].Error != "":
		return nil, llm.SanitizeText(replies[0].Error)
	case replies[0].Content == nil:
		return nil, "no content in response"
	}
	v, err := jsonparse.Parse(llm.SanitizeText(*replies[0].Content))
	if err != nil {
		return nil, "failed to parse JSON: " + err.Error()
	}
	envelope := CoerceFactResponse(v)
	if envelope == nil {
		return nil, fmt.Sprintf("LLM reply had no top-level 'facts' list (%s)", pyval.TypeName(v))
	}
	list, _ := envelope.Get("facts")
	facts, _ = list.([]any)
	return facts, ""
}

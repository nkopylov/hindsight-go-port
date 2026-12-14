package handlers

import (
	"errors"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

const (
	dryRunPath           = "/v1/default/banks/{bank_id}/memories/dry-run-extract"
	dryRunRequireEnabled = "hindsight_api.api.http._register_routes.<locals>._require_dry_run_enabled"
)

var dryRunOverrides = []string{"retain_mission", "retain_extraction_mode", "retain_custom_instructions",
	"retain_extract_causal_links", "retain_chunk_size", "entity_labels", "entities_allow_free_form", "llm_output_language"}

func (rr *retainer) registerDryRun() error {
	enabled := rr.s.d.Engine.Config.Static.EnableDryRunExtract
	dep := func(call string, _ map[string]any) error {
		if call == dryRunRequireEnabled && !enabled {
			return errmap.New(http.StatusNotFound,
				"Dry-run extraction is disabled. Set HINDSIGHT_API_ENABLE_DRY_RUN_EXTRACT=true to re-enable.")
		}
		return nil
	}
	return rr.s.handleWith(http.MethodPost, dryRunPath, dep, rr.dryRun)
}

func zonedOf(d binding.DateTime) *pyiso.Zoned {
	if d.Py != nil {
		return &pyiso.Zoned{DateTime: *d.Py}
	}
	t := d.T
	z := pyiso.Zoned{DateTime: pyiso.DateTime{Year: t.Year(), Month: int(t.Month()), Day: t.Day(), Hour: t.Hour(),
		Minute: t.Minute(), Second: t.Second(), Microsecond: t.Nanosecond() / 1000, Aware: d.Aware}}
	if d.Aware {
		_, off := t.Zone()
		z.OffsetUS = int64(off) * 1_000_000
	}
	return &z
}

// chunkOfFacts is the chunk each fact came from, by the per-chunk counts; nil past them.
func chunkOfFacts(counts []int, total int) []*int {
	var out []*int
	for i, n := range counts {
		for range n {
			out = append(out, &i)
		}
	}
	for len(out) < total {
		out = append(out, nil)
	}
	return out[:total]
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (rr *retainer) dryRun(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	m, ok := b.Model("body")
	if !ok {
		errmap.WriteEscaped(w, errors.New("binding: body is not a model"))
		return
	}
	field := func(k string) any { v, _ := m.Fields.Get(k); return v }
	content, isStr := field("content").(string)
	if !isStr {
		errmap.Write(w, errmap.New(http.StatusBadRequest, blockContentRefusal))
		return
	}
	fail := func(err error) {
		var ve *engine.ErrValue
		var pe *pyval.Exception
		switch {
		case errors.As(err, &ve):
			errmap.Write(w, errmap.New(http.StatusBadRequest, ve.Msg))
		case errors.As(err, &pe) && pe.Class == "ValueError":
			errmap.Write(w, errmap.New(http.StatusBadRequest, pe.Msg))
		default:
			WriteError(w, err, "/v1/default/banks/"+bankID+"/memories/dry-run-extract")
		}
	}
	e := rr.s.d.Engine
	ctx, err := e.Authenticate(r.Context(), RequestContext(r))
	if err != nil {
		fail(err)
		return
	}
	res, err := e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		fail(err)
		return
	}
	strategy, _ := field("strategy").(string)
	if strategy == "" {
		strategy, _ = res.Get("retain_default_strategy").(string)
	}
	if strategy != "" {
		if res, err = e.Resolver.ApplyStrategy(res, strategy); err != nil {
			fail(err)
			return
		}
	}
	overrides := map[string]any{}
	if e.Config.Static.LLMProvider == "none" {
		overrides["retain_extraction_mode"] = "chunks"
	}
	for _, k := range dryRunOverrides {
		v := field(k)
		if v == nil {
			continue
		}
		if k == "entity_labels" {
			groups, _ := v.([]any)
			dumped := make([]any, len(groups))
			for i, g := range groups {
				if gm, ok := g.(*binding.Model); ok {
					dumped[i] = gm.Dump()
				} else {
					dumped[i] = g
				}
			}
			v = dumped
		}
		overrides[k] = v
	}
	get := func(name string) any {
		if v, ok := overrides[name]; ok {
			return v
		}
		return res.Get(name)
	}
	xs, err := extract.SettingsFrom(res.Static, get)
	if err != nil {
		fail(err)
		return
	}
	if v, ok := overrides["retain_extract_causal_links"].(bool); ok {
		xs.Prompt.ExtractCausalLinks, xs.CausalLinks = v, v
	}
	if v, ok := overrides["llm_output_language"].(string); ok {
		xs.Prompt.OutputLanguage = v
	}
	ctxText, _ := field("context").(string)
	agent, _ := field("agent_name").(string)
	c := extract.Content{Content: content, Context: ctxText, AgentName: agent}
	if ts, ok := field("timestamp").(binding.DateTime); ok {
		c.EventDate = zonedOf(ts)
	}
	x := &extract.Extractor{LLM: rr.rt.LLM, Provider: rr.rt.LLM.Name, Model: rr.rt.LLM.Model, Settings: xs}
	out := apiresp.DryRunExtractionResult{Facts: []apiresp.ExtractedFact{}, Chunks: []apiresp.ExtractionChunk{}}

	if xs.Mode == "chunks" {
		got, err := x.FromContents(ctx, []extract.Content{c})
		if err != nil {
			fail(err)
			return
		}
		counts := make([]int, len(got.Chunks))
		for i, ch := range got.Chunks {
			counts[i] = ch.FactCount
			out.Chunks = append(out.Chunks, apiresp.ExtractionChunk{Text: ch.ChunkText, FactCount: ch.FactCount})
		}
		chunkOf := chunkOfFacts(counts, len(got.Facts))
		for i, f := range got.Facts {
			out.Facts = append(out.Facts, apiresp.ExtractedFact{Text: f.FactText, FactType: f.FactType,
				OccurredStart: isoOrNil(f.OccurredStart), OccurredEnd: isoOrNil(f.OccurredEnd), Entities: nonNil(f.Entities),
				ChunkIndex: chunkOf[i], Attachments: []apiresp.ExtractedFactAttachment{}})
		}
		writeModel(w, out)
		return
	}

	op := "retain"
	tc := llm.OperationTraceContext(ctx, &bankID, &op, nil)
	ctx = llm.WithSafetySettings(llm.WithTraceContext(ctx, tc), res.Get(llm.SafetySettingsField))
	got, usage, err := x.FromText(ctx, c)
	if err != nil {
		fail(err)
		return
	}
	counts := make([]int, len(got.Chunks))
	for i, ch := range got.Chunks {
		counts[i] = ch.FactCount
		out.Chunks = append(out.Chunks, apiresp.ExtractionChunk{Text: ch.Text, FactCount: ch.FactCount})
	}
	chunkOf := chunkOfFacts(counts, len(got.Facts))
	for i, f := range got.Facts {
		out.Facts = append(out.Facts, apiresp.ExtractedFact{Text: f.Fact, FactType: f.FactType, OccurredStart: f.OccurredStart,
			OccurredEnd: f.OccurredEnd, Entities: nonNil(f.Entities), ChunkIndex: chunkOf[i],
			Attachments: []apiresp.ExtractedFactAttachment{}})
	}
	out.Usage = apiresp.TokenUsage{InputTokens: int(usage.InputTokens), OutputTokens: int(usage.OutputTokens),
		TotalTokens: int(usage.TotalTokens), CachedTokens: int(usage.CachedTokens), ThoughtsTokens: int(usage.ThoughtsTokens)}
	writeModel(w, out)
}

func isoOrNil(z *pyiso.Zoned) *string {
	if z == nil {
		return nil
	}
	s := z.Isoformat()
	return &s
}

package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/admission"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/middleware"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func init() { registrars = append(registrars, (*Server).registerRecall) }

const recallPath = "/v1/default/banks/{bank_id}/memories/recall"

type recaller struct {
	s         *Server
	svc       *pipeline.Service
	admission *admission.Controller
}

func (s *Server) registerRecall() error {
	if s.banks == nil {
		return nil
	}
	svc, err := s.recallPipeline()
	if err != nil {
		return err
	}
	e := s.d.Engine
	rc := &recaller{s: s, svc: svc, admission: admission.FromConfig(&e.Config.Static)}
	return s.Handle(http.MethodPost, recallPath, rc.recall)
}

// recallPipeline is the process's recall service, built on first use: its one limit of
// HINDSIGHT_API_RECALL_MAX_CONCURRENT covers the recalls of HTTP, reflect and MCP.
func (s *Server) recallPipeline() (*pipeline.Service, error) {
	if s.recallSvc != nil {
		return s.recallSvc, nil
	}
	e := s.d.Engine
	st := &e.Config.Static
	ce, err := s.crossEncoder()
	if err != nil {
		return nil, err
	}
	emb, err := s.embeddings()
	if err != nil {
		return nil, err
	}
	an, err := temporal.NewQueryAnalyzer(st.QueryAnalyzer, st.QueryAnalyzerLanguages, dateparse.Searcher{})
	if err != nil {
		return nil, err
	}
	enc, err := tokenizer.Get(st.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	store := pg.New(e.Names)
	s.recallSvc = pipeline.New(pipeline.Deps{
		Static: st, Clock: e.Clock, Scoped: e.Scoped, Engine: e, Banks: s.banks,
		BankConfig: func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
			return e.Resolver.BankConfig(ctx, bankID, true)
		},
		Pool: e.Pool, ReadPool: e.ReadPool, Memories: store, Graph: pg.NewLinkExpansion(store, st),
		EmbedQuery: func(ctx context.Context, q string) ([]float64, error) {
			v, err := emb.Embed(ctx, []string{q}, embeddings.Query)
			if err != nil {
				return nil, err
			}
			return v[0], nil
		},
		Analyzer: an, Reranker: ce, Encoding: enc, Enrich: store,
		ResolveTagGroups: entities.New(e, s.banks).ResolveFuzzyTagGroups,
	})
	return s.recallSvc, nil
}

func floatField(m *binding.Model, key string) *float64 {
	if m == nil {
		return nil
	}
	v, _ := m.Fields.Get(key)
	switch x := v.(type) {
	case float64:
		return &x
	case int64:
		f := float64(x)
		return &f
	}
	return nil
}

func boolField(m *binding.Model, key string) *bool {
	v, _ := m.Fields.Get(key)
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

func modelField(m *binding.Model, key string) *binding.Model {
	v, _ := m.Fields.Get(key)
	sub, _ := v.(*binding.Model)
	return sub
}

func (rc *recaller) recall(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	if entered := middleware.Entered(r.Context()); !entered.IsZero() {
		rc.s.d.Metrics.RecordRecallPhase(r.Context(), "http_to_handler", clock.Since(entered), false)
	}
	bankID, _ := b.Values["bank_id"].(string)
	m, ok := b.Model("request")
	if !ok {
		errmap.WriteEscaped(w, errors.New("binding: request is not a model"))
		return
	}
	release, err := rc.admission.Admit(r.Context(), admission.Recall, true)
	if err != nil {
		WriteError(w, err, recallPath)
		return
	}
	defer release()
	get := func(k string) any { v, _ := m.Fields.Get(k); return v }

	req := pipeline.Request{RC: RequestContext(r), BankID: bankID, TagsMatch: tags.Any}
	req.Query, _ = get("query").(string)
	if s, ok := get("budget").(string); ok {
		req.Budget = s
	}
	if n, ok := get("max_tokens").(int64); ok {
		req.MaxTokens = int(n)
	}
	if l, ok := get("types").([]any); ok && len(l) > 0 {
		req.FactTypes = stringList(l)
	}
	if ts, ok := get("query_timestamp").(string); ok && ts != "" {
		d, err := pyiso.FromISOFormat(strings.ReplaceAll(ts, "Z", "+00:00"))
		if err != nil {
			errmap.Write(w, errmap.New(http.StatusBadRequest,
				"Invalid query_timestamp format. Expected ISO format (e.g., '2023-05-30T23:40:00'): "+err.Error()))
			return
		}
		t := d.Time()
		req.QuestionDate = &t
	}
	if v, ok := get("prefer_observations").(bool); ok {
		req.PreferObservations = &v
	}
	if l, ok := get("tags").([]any); ok {
		req.Tags = stringList(l)
	}
	if s, ok := get("tags_match").(string); ok {
		req.TagsMatch = tags.Match(s)
	}
	if ms := modelField(m, "min_scores"); ms != nil {
		req.MinScores = &pipeline.MinScores{Semantic: floatField(ms, "semantic"), Keyword: floatField(ms, "keyword"),
			Reranker: floatField(ms, "reranker"), Final: floatField(ms, "final")}
	}
	if o := modelField(m, "rerank"); o != nil {
		req.Prune, req.Dedup = boolField(o, "prune"), boolField(o, "dedup")
	}
	inc := modelField(m, "include")
	req.Trace, _ = get("trace").(bool)
	if get("tag_groups") != nil {
		raw, _ := m.Dump().Get("tag_groups")
		groups, err := tags.ParseGroups(raw)
		if err != nil {
			errmap.WriteEscaped(w, err)
			return
		}
		req.TagGroups = groups
	}
	if tw := modelField(m, "temporal_window"); tw != nil {
		start, _ := tw.Fields.Get("start")
		end, _ := tw.Fields.Get("end")
		s, _ := start.(binding.DateTime)
		e, _ := end.(binding.DateTime)
		req.TemporalWindow = &temporal.Window{Start: s.T, End: e.T}
	}
	includeOptions(&req, inc)

	started := clock.MonoNow()
	res, err := rc.svc.Recall(r.Context(), req)
	elapsed := clock.Since(started)
	rc.s.d.Metrics.RecordOperation(r.Context(), metrics.Operation{Name: "recall", Source: "api", BankID: bankID, Budget: req.Budget,
		MaxTokens: req.MaxTokens, Duration: elapsed, Outcome: operationOutcome(r.Context(), err)})
	if err != nil {
		writeRecallError(w, r, bankID, err)
		return
	}
	engineDone := clock.MonoNow()
	rc.s.d.Metrics.RecordRecallPhase(r.Context(), "engine_call", elapsed, true)
	resp := apiresp.RecallResponse{Results: make([]apiresp.RecallResult, 0, len(res.Facts))}
	for _, f := range res.Facts {
		resp.Results = append(resp.Results, recallResult(f))
	}
	if err := rc.attach(r.Context(), req.RC, bankID, res, &resp); err != nil {
		writeRecallError(w, r, bankID, err)
		return
	}
	if err := rc.included(r.Context(), &resp, req, res); err != nil {
		writeRecallError(w, r, bankID, err)
		return
	}
	if res.Trace != nil {
		resp.Trace = &apiresp.Object{}
		for k, v := range res.Trace.All() {
			resp.Trace.Set(k, apiresp.Any{V: v})
		}
	}
	rc.s.d.Metrics.RecordRecallPhase(r.Context(), "post_engine", clock.Since(engineDone), false)
	writeModel(w, resp)
}

// attach adds to each result the attachments its memory came from.
func (rc *recaller) attach(ctx context.Context, reqCtx *engine.RequestContext, bankID string, res *pipeline.Result, resp *apiresp.RecallResponse) error {
	var ids, observations []string
	for _, f := range res.Facts {
		ids = append(ids, f.ID)
		if f.FactType == "observation" {
			observations = append(observations, f.ID)
		}
	}
	found, err := rc.s.attachments().ForMemories(ctx, reqCtx, bankID, ids, observations)
	if err != nil {
		return err
	}
	for i, f := range res.Facts {
		resp.Results[i].Attachments = attachmentModels(bankID, found[f.ID])
	}
	return nil
}

func isoOpt(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := pyfmt.Isoformat(t.UTC())
	return &s
}

func recallResult(f pipeline.Fact) apiresp.RecallResult {
	r := f.RetrievalResult
	out := apiresp.RecallResult{ID: r.ID, Text: r.Text, Context: r.Context, DocumentID: r.DocumentID, ChunkID: r.ChunkID}
	ft := r.FactType
	out.Type = &ft
	out.OccurredStart, out.OccurredEnd, out.MentionedAt = isoOpt(r.OccurredStart), isoOpt(r.OccurredEnd), isoOpt(r.MentionedAt)
	if n := r.ObservationProofCount(); n != nil {
		pc := int(*n)
		out.ProofCount = &pc
	}
	if r.Metadata != nil {
		md := &apiresp.Map[string]{}
		for k, v := range r.Metadata.All() {
			switch x := v.(type) {
			case nil:
			case string:
				md.Set(k, x)
			default:
				md.Set(k, pyval.Repr(x))
			}
		}
		out.Metadata = md
	}
	if r.Tags != nil {
		t := append([]string{}, r.Tags...)
		out.Tags = &t
	}
	sc := apiresp.RecallScores{Final: apiresp.Float(f.Scores.Final)}
	sc.Reranker = optFloat(f.Scores.Reranker)
	sc.Semantic = optFloat(f.Scores.Semantic)
	sc.Keyword = optFloat(f.Scores.Keyword)
	out.Scores = &sc
	return out
}

func optFloat(p *float64) *apiresp.Float {
	if p == nil {
		return nil
	}
	v := apiresp.Float(*p)
	return &v
}

func intField(m *binding.Model, key string, def int) int {
	if v, ok := m.Fields.Get(key); ok {
		if n, ok := v.(int64); ok {
			return int(n)
		}
	}
	return def
}

// includeOptions reads the request's include block: a present option turns its enrichment on with
// its token limits, null (or absent) leaves it off.
func includeOptions(req *pipeline.Request, inc *binding.Model) {
	req.MaxEntityTokens, req.MaxChunkTokens, req.MaxSourceFactsTokens, req.MaxSourceFactsTokensPerObservation = 500, 8192, 4096, -1
	if inc == nil {
		return
	}
	if e := modelField(inc, "entities"); e != nil {
		req.IncludeEntities, req.MaxEntityTokens = true, intField(e, "max_tokens", 500)
	}
	if c := modelField(inc, "chunks"); c != nil {
		req.IncludeChunks, req.MaxChunkTokens = true, intField(c, "max_tokens", 8192)
	}
	if sf := modelField(inc, "source_facts"); sf != nil {
		req.IncludeSourceFacts = true
		req.MaxSourceFactsTokens = intField(sf, "max_tokens", 4096)
		req.MaxSourceFactsTokensPerObservation = intField(sf, "max_tokens_per_observation", -1)
	}
}

// includedResponse adds the entities, chunks and source facts of res to resp, and the facts'
// entity names and source fact ids.
func (rc *recaller) included(ctx context.Context, resp *apiresp.RecallResponse, req pipeline.Request, res *pipeline.Result) error {
	for i, f := range res.Facts {
		if f.Entities != nil {
			e := append([]string{}, f.Entities...)
			resp.Results[i].Entities = &e
		}
		if f.SourceFactIDs != nil {
			ids := append([]string{}, f.SourceFactIDs...)
			resp.Results[i].SourceFactIDs = &ids
		}
	}
	if len(res.Chunks) > 0 {
		var ids []string
		for _, c := range res.Chunks {
			ids = append(ids, attachments.PlaceholderIDs(c.Text)...)
		}
		found, err := rc.s.attachments().Resolve(ctx, req.RC, req.BankID, ids)
		if err != nil {
			return err
		}
		chunks := &apiresp.Map[apiresp.ChunkData]{}
		for _, c := range res.Chunks {
			var own []pg.Attachment
			seen := map[string]bool{}
			for _, id := range attachments.PlaceholderIDs(c.Text) {
				if a, ok := found[id]; ok && !seen[id] {
					seen[id] = true
					own = append(own, a)
				}
			}
			chunks.Set(c.ID, apiresp.ChunkData{ID: c.ID, Text: c.Text, ChunkIndex: c.Index, Truncated: c.Truncated,
				Attachments: attachmentModels(req.BankID, own)})
		}
		resp.Chunks = chunks
	}
	if len(res.Entities) > 0 {
		ents := &apiresp.Map[apiresp.EntityStateResponse]{}
		for _, e := range res.Entities {
			ents.Set(e.CanonicalName, apiresp.EntityStateResponse{EntityID: e.EntityID, CanonicalName: e.CanonicalName,
				Observations: []apiresp.EntityObservationResponse{}})
		}
		resp.Entities = ents
	}
	if len(res.SourceFacts) > 0 {
		sf := &apiresp.Map[apiresp.RecallResult]{}
		for _, f := range res.SourceFacts {
			sf.Set(f.ID, sourceFactResult(f))
		}
		resp.SourceFacts = sf
	}
	if req.IncludeSourceFacts && !res.NoTypes {
		t := res.SourceFactsTruncated
		resp.SourceFactsTruncated = &t
	}
	return nil
}

func sourceFactResult(f pipeline.SourceFact) apiresp.RecallResult {
	out := recallResult(pipeline.Fact{RetrievalResult: f.RetrievalResult})
	out.Scores = nil
	return out
}

// writeRecallError answers a failed recall: 499 once the client is gone, 504 for a database
// timeout outside the search stages, otherwise as any handler error.
func writeRecallError(w http.ResponseWriter, r *http.Request, bankID string, err error) {
	switch {
	case r.Context().Err() != nil:
		slog.Info("[RECALL CANCELLED] bank=" + bankID + " reason=client disconnected")
		errmap.Write(w, errmap.New(499, "client disconnected"))
	case errors.Is(err, context.DeadlineExceeded):
		errmap.Write(w, errmap.New(http.StatusGatewayTimeout,
			"Request timed out while searching memories. Try a shorter or more specific query."))
	default:
		WriteError(w, err, recallPath)
	}
}

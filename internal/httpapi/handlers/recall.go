package handlers

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/admission"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func init() { registrars = append(registrars, (*Server).registerRecall) }

const recallPath = "/v1/default/banks/{bank_id}/memories/recall"

// defaultAnalyzerLanguages are the analyzer's languages when none are configured.
var defaultAnalyzerLanguages = []string{"en", "ru", "de"}

type recaller struct {
	s         *Server
	svc       *pipeline.Service
	store     *pg.Store
	admission *admission.Controller
}

func (s *Server) registerRecall() error {
	if s.banks == nil {
		return nil
	}
	e := s.d.Engine
	st := &e.Config.Static
	ce, err := rerank.FromConfig(st, e.Config.Bank.EnableReranking)
	if err != nil {
		return err
	}
	emb, err := embeddings.FromConfig(st, os.Environ())
	if err != nil {
		return err
	}
	if err := emb.Initialize(context.Background()); err != nil {
		return err
	}
	trace := llmtrace.NewRecorder(st, func() *pool.Pool { return e.Pool }, e.Names, e.Clock)
	emb.Recorder = llmtrace.Embeddings{R: trace}
	emb.BankID = func(ctx context.Context) string {
		if tc := llm.TraceContextFrom(ctx); tc != nil && tc.BankID != nil {
			return *tc.BankID
		}
		return ""
	}
	langs := defaultAnalyzerLanguages
	if st.QueryAnalyzerLanguages != nil {
		langs = *st.QueryAnalyzerLanguages
	}
	an, err := temporal.NewAnalyzer(langs, dateparse.Searcher{})
	if err != nil {
		return err
	}
	enc, err := tokenizer.Get(st.TokenizerEncoding)
	if err != nil {
		return err
	}
	store := pg.New(e.Names)
	rc := &recaller{s: s, store: store, admission: admission.FromConfig(st)}
	rc.svc = pipeline.New(pipeline.Deps{
		Static: st, Clock: e.Clock, Authenticate: e.Authenticate, Banks: s.banks,
		BankConfig: func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
			return e.Resolver.BankConfig(ctx, bankID, true)
		},
		Pool: e.Pool, Memories: store, Graph: pg.NewLinkExpansion(store, st),
		EmbedQuery: func(ctx context.Context, q string) ([]float64, error) {
			v, err := emb.Embed(ctx, []string{q}, embeddings.Query)
			if err != nil {
				return nil, err
			}
			return v[0], nil
		},
		Analyzer: an, Reranker: ce, Encoding: enc,
	})
	s.drains = append(s.drains, trace.FlushOnShutdown)
	return s.Handle(http.MethodPost, recallPath, rc.recall)
}

func notImplemented(w http.ResponseWriter) {
	errmap.Write(w, errmap.New(http.StatusNotImplemented, "Not implemented yet"))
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

func modelField(m *binding.Model, key string) *binding.Model {
	v, _ := m.Fields.Get(key)
	sub, _ := v.(*binding.Model)
	return sub
}

func (rc *recaller) recall(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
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
	inc := modelField(m, "include")
	trace, _ := get("trace").(bool)
	if trace || get("tag_groups") != nil || get("temporal_window") != nil ||
		(inc != nil && (modelField(inc, "entities") != nil || modelField(inc, "chunks") != nil || modelField(inc, "source_facts") != nil)) {
		notImplemented(w)
		return
	}

	res, err := rc.svc.Recall(r.Context(), req)
	if errors.Is(err, pipeline.ErrNotImplemented) {
		notImplemented(w)
		return
	}
	if err != nil {
		WriteError(w, err, recallPath)
		return
	}
	resp := apiresp.RecallResponse{Results: make([]apiresp.RecallResult, 0, len(res.Facts))}
	for _, f := range res.Facts {
		resp.Results = append(resp.Results, recallResult(f))
	}
	if err := rc.attachments(r.Context(), req.RC, bankID, res); err != nil {
		WriteError(w, err, recallPath)
		return
	}
	writeModel(w, resp)
}

// attachments makes the reads that resolve the results' attachments: the bank profile, each
// result's attachment ids and, with observations among them, the bank's attachment probe.
// Resolving attachment rows is not ported, so finding any is an error.
func (rc *recaller) attachments(ctx context.Context, reqCtx *engine.RequestContext, bankID string, res *pipeline.Result) error {
	if len(res.Facts) == 0 {
		return nil
	}
	ctx, err := rc.s.d.Engine.Authenticate(ctx, reqCtx)
	if err != nil {
		return err
	}
	var ids, observations []string
	seen := map[string]bool{}
	for _, f := range res.Facts {
		if !seen[f.ID] {
			seen[f.ID] = true
			ids = append(ids, f.ID)
		}
		if f.FactType == "observation" {
			observations = append(observations, f.ID)
		}
	}
	p, err := rc.s.banks.GetProfile(ctx, reqCtx, bankID)
	if err != nil || p == nil {
		return err
	}
	c, err := rc.s.d.Engine.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	found, err := rc.store.RecallAttachmentRefs(ctx, c.Conn, bankID, ids, observations)
	if err != nil {
		return err
	}
	if found {
		return errors.New("recall: resolving memory attachments is not implemented")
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
	if r.Metadata != nil {
		md := &apiresp.Map[string]{}
		for k, v := range r.Metadata.All() {
			s, _ := v.(string)
			md.Set(k, s)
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

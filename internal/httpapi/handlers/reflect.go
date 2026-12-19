package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/admission"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func init() { registrars = append(registrars, (*Server).registerReflect) }

const reflectPath = "/v1/default/banks/{bank_id}/reflect"

type reflecter struct {
	s         *Server
	svc       *reflect.Service
	store     *pg.Store
	admission *admission.Controller
}

func (s *Server) registerReflect() error {
	if s.banks == nil {
		return nil
	}
	svc, err := s.reflectService()
	if err != nil {
		return err
	}
	rf := &reflecter{s: s, svc: svc, store: svc.Store, admission: admission.FromConfig(&s.d.Engine.Config.Static)}
	return s.Handle(http.MethodPost, reflectPath, rf.reflect)
}

// reflectService is the process's reflect service, built on first use.
func (s *Server) reflectService() (*reflect.Service, error) {
	if s.reflectSvc != nil {
		return s.reflectSvc, nil
	}
	e := s.d.Engine
	st := &e.Config.Static
	emb, err := s.embeddings()
	if err != nil {
		return nil, err
	}
	ce, err := s.crossEncoder()
	if err != nil {
		return nil, err
	}
	langs := defaultAnalyzerLanguages
	if st.QueryAnalyzerLanguages != nil {
		langs = *st.QueryAnalyzerLanguages
	}
	an, err := temporal.NewAnalyzer(langs, dateparse.Searcher{})
	if err != nil {
		return nil, err
	}
	enc, err := tokenizer.Get(st.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	rec := s.llmTrace()
	provider, err := reflect.NewLLM(e.Config, e.Clock, rec)
	if err != nil {
		return nil, err
	}
	embedQuery := func(ctx context.Context, q string) ([]float64, error) {
		v, err := emb.Embed(ctx, []string{q}, embeddings.Query)
		if err != nil {
			return nil, err
		}
		return v[0], nil
	}
	embedDocs := func(ctx context.Context, texts []string) ([][]float64, error) {
		return emb.Embed(ctx, texts, embeddings.Document)
	}
	store := pg.New(e.Names)
	ents := entities.New(e, s.banks)
	recaller := pipeline.New(pipeline.Deps{
		Static: st, Clock: e.Clock, Authenticate: e.Authenticate, Banks: s.banks,
		BankConfig: func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
			return e.Resolver.BankConfig(ctx, bankID, true)
		},
		Pool: e.Pool, Memories: store, Graph: pg.NewLinkExpansion(store, st), EmbedQuery: embedQuery,
		Analyzer: an, Reranker: ce, Encoding: enc, Enrich: store, ResolveTagGroups: ents.ResolveFuzzyTagGroups,
	})
	s.reflectSvc = &reflect.Service{
		Engine: e, Banks: s.banks, Directives: directives.New(e, s.banks), Store: store,
		Tools: &tools.Tools{Names: e.Names, Store: store, MentalModels: mentalmodels.New(e, s.banks, embedDocs),
			Recaller: recaller, Encoding: enc},
		ResolveTagGroups: ents.ResolveFuzzyTagGroups, EmbedQuery: embedQuery, LLM: provider, Encoding: enc,
	}
	return s.reflectSvc, nil
}

func strList(v any) []string {
	l, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l))
	for _, x := range l {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func optInt(v any) *int {
	if n, ok := v.(int64); ok {
		i := int(n)
		return &i
	}
	return nil
}

func (rf *reflecter) reflect(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	m, ok := b.Model("request")
	if !ok {
		errmap.WriteEscaped(w, errors.New("binding: request is not a model"))
		return
	}
	release, err := rf.admission.Admit(r.Context(), admission.Reflect, true)
	if err != nil {
		WriteError(w, err, reflectPath)
		return
	}
	defer release()
	d := m.Dump()
	get := func(k string) any { v, _ := d.Get(k); return v }

	req := reflect.Request{RC: RequestContext(r), BankID: bankID, TagsMatch: tags.Any, MaxTokens: 4096}
	query, _ := get("query").(string)
	req.Abstain, _ = get("abstain").(bool)
	if c, _ := get("context").(string); c != "" && req.Abstain {
		req.Context = &c
	} else if c != "" {
		query = query + "\n\nAdditional context: " + c
	}
	req.Query = query
	req.Budget, _ = get("budget").(string)
	if n := optInt(get("max_tokens")); n != nil {
		req.MaxTokens = *n
	}
	req.ResponseSchema, _ = get("response_schema").(*pyjson.OrderedMap)
	if get("tags") != nil {
		req.Tags = strList(get("tags"))
	}
	if s, ok := get("tags_match").(string); ok {
		req.TagsMatch = tags.Match(s)
	}
	if raw := get("tag_groups"); raw != nil {
		groups, err := tags.ParseGroups(raw)
		if err != nil {
			errmap.WriteEscaped(w, err)
			return
		}
		req.TagGroups = groups
	}
	req.ApplyAllDirectives, _ = get("apply_all_directives").(bool)
	if get("fact_types") != nil {
		req.FactTypes = strList(get("fact_types"))
	}
	req.ExcludeMentalModels, _ = get("exclude_mental_models").(bool)
	if get("exclude_mental_model_ids") != nil {
		req.ExcludeMentalModelIDs = strList(get("exclude_mental_model_ids"))
	}
	req.ObservationsMaxTokens = optInt(get("reflect_search_observations_max_tokens"))
	if v, ok := get("reflect_search_observations_include_entities").(bool); ok {
		req.ObservationsIncludeEntities = &v
	}
	req.MentalModelsSearchMaxTokens = optInt(get("reflect_search_mental_models_max_tokens"))
	inc, _ := get("include").(*pyjson.OrderedMap)
	facts, toolCalls := any(nil), any(nil)
	if inc != nil {
		facts, _ = inc.Get("facts")
		toolCalls, _ = inc.Get("tool_calls")
	}

	res, err := rf.svc.Reflect(r.Context(), req)
	if err != nil {
		writeReflectError(w, r, bankID, err)
		return
	}
	resp := apiresp.ReflectResponse{Text: res.Text, Abstained: res.Abstained, StructuredOutputError: res.StructuredOutputError}
	if res.StructuredOutput != nil {
		o := object(res.StructuredOutput)
		resp.StructuredOutput = &o
	}
	u := res.Usage
	resp.Usage = &apiresp.TokenUsage{InputTokens: int(u.InputTokens), OutputTokens: int(u.OutputTokens),
		TotalTokens: int(u.TotalTokens), CachedTokens: int(u.CachedTokens), ThoughtsTokens: int(u.ThoughtsTokens)}
	if facts != nil {
		bo, err := rf.basedOn(r.Context(), req.RC, bankID, &res.BasedOn)
		if err != nil {
			writeReflectError(w, r, bankID, err)
			return
		}
		resp.BasedOn = bo
	}
	if tc, ok := toolCalls.(*pyjson.OrderedMap); ok {
		withOutput := true
		if v, ok := tc.Get("output"); ok {
			withOutput, _ = v.(bool)
		}
		resp.Trace = reflectTrace(res, withOutput)
	}
	writeModel(w, resp)
}

func reflectTrace(res *reflect.ReflectResult, withOutput bool) *apiresp.ReflectTrace {
	t := &apiresp.ReflectTrace{ToolCalls: []apiresp.ReflectToolCall{}, LLMCalls: []apiresp.ReflectLLMCall{}}
	for _, c := range res.ToolTrace {
		call := apiresp.ReflectToolCall{Tool: c.Tool, DurationMs: int(c.DurationMS), Iteration: c.Iteration,
			StartedAtMs: c.StartedAtMS}
		if c.Input != nil {
			call.Input = object(c.Input)
		}
		if withOutput && c.Output != nil {
			o := object(c.Output)
			call.Output = &o
		}
		t.ToolCalls = append(t.ToolCalls, call)
	}
	for _, c := range res.LLMTrace {
		t.LLMCalls = append(t.LLMCalls, apiresp.ReflectLLMCall{Scope: c.Scope, DurationMs: int(c.DurationMS),
			StartedAtMs: c.StartedAtMS})
	}
	return t
}

func stringMap(m *pyjson.OrderedMap) *apiresp.Map[string] {
	if m == nil {
		return nil
	}
	out := &apiresp.Map[string]{}
	for k, v := range m.All() {
		s, _ := v.(string)
		out.Set(k, s)
	}
	return out
}

// basedOn is the evidence block: the memories (world, experience, opinion, observation), the
// mental models and the directives. Resolving the attachments a memory was drawn from is not
// ported, so finding any is an error.
func (rf *reflecter) basedOn(ctx context.Context, rc *engine.RequestContext, bankID string, b *reflect.BasedOn) (*apiresp.ReflectBasedOn, error) {
	out := &apiresp.ReflectBasedOn{Memories: []apiresp.ReflectFact{}, MentalModels: []apiresp.ReflectMentalModel{},
		Directives: []apiresp.ReflectDirective{}}
	var ids, observations []string
	for _, f := range b.Memories() {
		id, ft := f.ID, f.FactType
		rfact := apiresp.ReflectFact{ID: &id, Text: f.Text, Type: &ft, Context: f.Context, OccurredStart: f.OccurredStart,
			OccurredEnd: f.OccurredEnd, MentionedAt: f.MentionedAt, DocumentID: f.DocumentID, ChunkID: f.ChunkID,
			Metadata: stringMap(f.Metadata)}
		if f.Tags != nil {
			t := append([]string{}, f.Tags...)
			rfact.Tags = &t
		}
		out.Memories = append(out.Memories, rfact)
		if f.ID != "" {
			ids = append(ids, f.ID)
			if f.FactType == "observation" {
				observations = append(observations, f.ID)
			}
		}
	}
	for _, mm := range b.MentalModels {
		out.MentalModels = append(out.MentalModels, apiresp.ReflectMentalModel{ID: mm.ID, Text: mm.Text, Context: mm.Context})
	}
	for _, d := range b.Directives {
		out.Directives = append(out.Directives, apiresp.ReflectDirective{ID: d.ID, Name: d.Name, Content: d.Content})
	}
	if len(ids) == 0 {
		return out, nil
	}
	ctx, err := rf.s.d.Engine.Authenticate(ctx, rc)
	if err != nil {
		return nil, err
	}
	c, err := rf.s.d.Engine.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	found, err := rf.store.RecallAttachmentRefs(ctx, c.Conn, bankID, ids, observations)
	if err != nil {
		return nil, err
	}
	if found {
		return nil, errors.New("reflect: resolving memory attachments is not implemented")
	}
	return out, nil
}

// writeReflectError answers a failed reflect: 499 once the client is gone, 400 without an LLM,
// 500 for a run that produced no answer or could not gather its evidence, 504 past the wall
// timeout, otherwise as the catch-all.
func writeReflectError(w http.ResponseWriter, r *http.Request, bankID string, err error) {
	var ve *engine.ErrValidation
	var ae *apikey.AuthenticationError
	var he *errmap.HTTPError
	var na *reflect.LLMNotAvailableError
	var noAnswer *reflect.NoAnswerError
	var callErr *reflect.ToolCallError
	var execErr *reflect.ToolExecutionError
	var te *reflect.TimeoutError
	switch {
	case r.Context().Err() != nil:
		slog.Info("[REFLECT CANCELLED] bank=" + bankID + " reason=client disconnected")
		errmap.Write(w, errmap.New(499, "client disconnected"))
	case errors.As(err, &ve):
		errmap.Write(w, errmap.New(ve.Status, ve.Reason))
	case errors.As(err, &ae):
		errmap.Write(w, errmap.New(http.StatusUnauthorized, ae.Error()))
	case errors.As(err, &he):
		errmap.Write(w, he)
	case errors.As(err, &na):
		errmap.Write(w, errmap.New(http.StatusBadRequest, na.Msg))
	case errors.As(err, &noAnswer):
		slog.Warn("Reflect produced no answer in bank " + bankID + ": " + noAnswer.Msg)
		errmap.Write(w, errmap.New(http.StatusInternalServerError, noAnswer.Msg))
	case errors.As(err, &callErr):
		slog.Warn("Reflect tool-calling failure in bank " + bankID + ": " + callErr.Msg)
		errmap.Write(w, errmap.New(http.StatusInternalServerError, callErr.Msg))
	case errors.As(err, &execErr):
		if e := errmap.Expected(execErr); e != nil {
			errmap.Write(w, e)
			return
		}
		slog.Warn("Reflect retrieval failure in bank " + bankID + ": " + execErr.Msg)
		errmap.Write(w, errmap.New(http.StatusInternalServerError, execErr.Msg))
	case errors.As(err, &te):
		slog.Error("Timeout in /v1/default/banks/" + bankID + "/reflect: " + te.Msg)
		errmap.Write(w, errmap.New(http.StatusGatewayTimeout, te.Msg))
	default:
		errmap.Write(w, errmap.Internal(err, "/v1/default/banks/"+bankID+"/reflect"))
	}
}

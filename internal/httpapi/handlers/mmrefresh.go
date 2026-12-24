package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refresh"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

func init() { registrars = append(registrars, (*Server).registerMentalModelRefresh) }

// MentalModelRefresh is the process's refresh service, built on first use; the worker runs its
// refresh_mental_model tasks on it.
func (s *Server) MentalModelRefresh() (*refresh.Service, error) {
	if s.refresh != nil {
		return s.refresh, nil
	}
	if s.banks == nil {
		return nil, errors.New("mental model refresh: no database")
	}
	e := s.d.Engine
	st := &e.Config.Static
	rs, err := s.reflectService()
	if err != nil {
		return nil, err
	}
	emb, err := s.embeddings()
	if err != nil {
		return nil, err
	}
	provider := rs.LLM
	if provider != nil && providers.OwnRefreshLLM(st) {
		if provider, err = providers.LLM(e.Config, providers.MentalModelRefresh, e.Clock, provider.Recorder); err != nil {
			return nil, err
		}
	}
	refreshReflect := *rs
	refreshReflect.LLM = provider
	models := mentalmodels.New(e, s.banks, func(ctx context.Context, texts []string) ([][]float64, error) {
		return emb.Embed(ctx, texts, embeddings.Document)
	})
	svc := &refresh.Service{
		Engine: e, Models: models, RefreshLLM: provider,
		Deps: refresh.Deps{
			Store:   &refresh.PGStore{Engine: e, Store: pg.New(e.Names)},
			Reflect: &refreshReflect,
			BankConfig: func(ctx context.Context, bankID string) (refresh.BankConfig, error) {
				res, err := e.Resolver.Resolve(ctx, bankID, true)
				if err != nil {
					return refresh.BankConfig{}, err
				}
				zone, _ := res.Get("default_timezone").(string)
				return refresh.BankConfig{EnableObservations: pyval.Truthy(res.Get("enable_observations")), Timezone: zone,
					GateDelta: pyval.Truthy(res.Get("mental_model_delta_use_decision_model"))}, nil
			},
			Monotonic: clock.Real{}, Encoding: rs.Encoding, ReflectMaxCompletionTokens: st.ReflectMaxCompletionTokens,
			Temperature: st.LLMTemperatureMentalModelRefresh, StrictSchema: st.LLMStrictSchemaReflect,
		},
	}
	if dm := e.Decision.Reflect; dm != nil {
		svc.Deps.Gate = &refresh.Gate{Model: dm, MaxMemories: st.MentalModelDeltaGateMaxMemories, Directives: gateDirectives(rs)}
	}
	if provider != nil {
		svc.StructuredOutput = func(ctx context.Context, content string, schema *pyjson.OrderedMap, id string, maxTokens *int) (reflect.StructuredOutput, error) {
			return reflect.StructuredOutputFor(ctx, st, rs.LLM, content, schema, id, maxTokens)
		}
	}
	s.refresh = svc
	return svc, nil
}

func gateDirectives(rs *reflect.Service) func(context.Context, refresh.Params, refresh.NewestQuery) ([]reflect.Directive, error) {
	return func(ctx context.Context, p refresh.Params, q refresh.NewestQuery) ([]reflect.Directive, error) {
		return rs.ActiveDirectives(ctx, p.RC, p.BankID, directives.ListOptions{Tags: q.Tags, Match: q.TagsMatch, Groups: q.TagGroups, IsolationMode: true})
	}
}

type mmRefreshRoutes struct {
	s   *Server
	svc *refresh.Service
}

func (s *Server) registerMentalModelRefresh() error {
	if s.banks == nil {
		return nil
	}
	svc, err := s.MentalModelRefresh()
	if err != nil {
		return err
	}
	m := mmRefreshRoutes{s: s, svc: svc}
	const base = "/v1/default/banks/{bank_id}/mental-models/{mental_model_id}"
	if err := s.Handle(http.MethodPost, base+"/refresh", m.refresh); err != nil {
		return err
	}
	return s.Handle(http.MethodPost, base+"/dry-run-refresh", m.dryRun)
}

func (m mmRefreshRoutes) refresh(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["mental_model_id"].(string)
	where := "/v1/default/banks/" + bankID + "/mental-models/" + id + "/refresh"
	var o submit.RefreshOptions
	if body, ok := b.Model("request"); ok {
		o.Mode = fieldString(body, "mode")
	}
	res, err := submit.RefreshMentalModel(r.Context(), m.s.d.Engine, RequestContext(r), bankID, id, o)
	var na submit.LLMNotAvailableError
	var ve interface{ Error() string }
	switch {
	case errors.As(err, &na):
		errmap.Write(w, errmap.New(http.StatusBadRequest, na.Error()))
		return
	case isValueError(err, &ve):
		errmap.Write(w, errmap.New(http.StatusNotFound, ve.Error()))
		return
	case err != nil:
		WriteError(w, err, where)
		return
	}
	out := pyjson.NewOrderedMap()
	out.Set("operation_id", res.OperationID)
	out.Set("status", "queued")
	writeRaw(w, out)
}

func (m mmRefreshRoutes) dryRun(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["mental_model_id"].(string)
	where := "/v1/default/banks/" + bankID + "/mental-models/" + id + "/dry-run-refresh"
	res, err := m.svc.DryRun(r.Context(), RequestContext(r), bankID, id)
	if err == nil && res == nil {
		err = errmap.New(http.StatusNotFound, fmt.Sprintf("Mental model %s not found", id))
	}
	var na *reflect.LLMNotAvailableError
	var ve interface{ Error() string }
	switch {
	case errors.As(err, &na):
		errmap.Write(w, errmap.New(http.StatusBadRequest, na.Msg))
		return
	case isValueError(err, &ve):
		errmap.Write(w, errmap.New(http.StatusBadRequest, ve.Error()))
		return
	case err != nil:
		WriteError(w, err, where)
		return
	}
	writeRaw(w, res.ModelDump())
}

// isValueError reports a ValueError (the engine's, or one a decoded value raised) and
// sets out to it.
func isValueError(err error, out *interface{ Error() string }) bool {
	var ev *engine.ErrValue
	if errors.As(err, &ev) {
		*out = ev
		return true
	}
	var pe *pyval.Exception
	if errors.As(err, &pe) && pe.Class == "ValueError" {
		*out = pe
		return true
	}
	return false
}

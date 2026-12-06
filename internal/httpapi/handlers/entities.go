package handlers

import (
	"fmt"
	"math/big"
	"net/http"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func init() { registrars = append(registrars, (*Server).registerEntities) }

func (s *Server) registerEntities() error {
	if s.banks == nil {
		return nil
	}
	es := entities.New(s.d.Engine, s.banks)
	for _, r := range []struct {
		path string
		h    func(*entities.Service, http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{"/v1/default/banks/{bank_id}/entities", listEntities},
		{"/v1/default/banks/{bank_id}/entities/graph", entityGraph},
		{"/v1/default/banks/{bank_id}/entities/{entity_id}", getEntity},
	} {
		h := r.h
		if err := s.Handle(http.MethodGet, r.path, func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { h(es, w, r, b) }); err != nil {
			return err
		}
	}
	return nil
}

func stringList(v any) []string {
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

// TagGroupsQuery decodes a tag_groups query parameter (absent or blank: no filter) and refuses it
// alongside tags; both refusals are 400.
func TagGroupsQuery(raw any, tagList []string) ([]tags.Group, error) {
	s, ok := raw.(string)
	if !ok || pyfmt.Strip(s) == "" {
		return nil, nil
	}
	v, err := pyjson.LoadsString(s)
	var groups []tags.Group
	if err == nil {
		groups, err = tags.ParseGroups(v)
	}
	if err != nil {
		return nil, errmap.New(http.StatusBadRequest, "Invalid tag_groups: "+err.Error())
	}
	if len(tagList) > 0 {
		return nil, errmap.New(http.StatusBadRequest,
			"'tags' and 'tag_groups' are mutually exclusive. Use 'tag_groups' for compound filtering.")
	}
	return groups, nil
}

func entityFilter(b *binding.Bound) (entities.Filter, error) {
	f := entities.Filter{Tags: stringList(b.Values["tags"]), Match: tags.Any}
	if m, ok := b.Values["tags_match"].(string); ok {
		f.Match = tags.Match(m)
	}
	var err error
	f.Groups, err = TagGroupsQuery(b.Values["tag_groups"], f.Tags)
	return f, err
}

func intArg(v any, def int64) *big.Int {
	switch x := v.(type) {
	case int64:
		return big.NewInt(x)
	case *big.Int:
		return x
	}
	return big.NewInt(def)
}

// metadataObject is a metadata dict field; any other JSON value fails the model's validation
// (str(ValidationError) for model).
func metadataObject(v any, model string) (*apiresp.Object, error) {
	switch m := v.(type) {
	case nil:
		return nil, nil
	case *pyjson.OrderedMap:
		o := object(m)
		return &o, nil
	}
	return nil, &engine.ErrValue{Msg: fmt.Sprintf("1 validation error for %s\nmetadata\n  Input should be a valid dictionary "+
		"[type=dict_type, input_value=%s, input_type=%s]\n    For further information visit https://errors.pydantic.dev/2.14/v/dict_type",
		model, truncatedRepr(v), pyval.TypeName(v))}
}

func truncatedRepr(v any) string {
	r := pyval.Repr(v)
	if len(r) <= 50 {
		return r
	}
	head := 25
	for !utf8.RuneStart(r[head]) {
		head--
	}
	tail := len(r) - 24
	for tail < len(r) && !utf8.RuneStart(r[tail]) {
		tail++
	}
	return r[:head] + "..." + r[tail:]
}

func listEntities(es *entities.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "/v1/default/banks/" + bankID + "/entities"
	f, err := entityFilter(b)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	page, err := es.List(r.Context(), RequestContext(r), bankID, "", f, intArg(b.Values["limit"], 100).Int64(), intArg(b.Values["offset"], 0))
	if err != nil {
		WriteError(w, err, where)
		return
	}
	resp := apiresp.EntityListResponse{Items: make([]apiresp.EntityListItem, len(page.Items)),
		Total: int(page.Total), Limit: int(page.Limit), Offset: int(page.Offset)}
	for i, e := range page.Items {
		md, err := metadataObject(e.Metadata, "EntityListItem")
		if err != nil {
			errmap.Write(w, errmap.Internal(err, where))
			return
		}
		resp.Items[i] = apiresp.EntityListItem{ID: e.ID, CanonicalName: e.CanonicalName, MentionCount: int(e.MentionCount),
			FirstSeen: e.FirstSeen, LastSeen: e.LastSeen, Metadata: md}
	}
	writeModel(w, resp)
}

func entityGraph(es *entities.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "/v1/default/banks/" + bankID + "/entities/graph"
	f, err := entityFilter(b)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	g, err := es.Graph(r.Context(), RequestContext(r), bankID, intArg(b.Values["limit"], 1000).Int64(), intArg(b.Values["min_count"], 1), f)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	resp := apiresp.EntityGraphResponse{Nodes: make([]apiresp.EntityGraphNode, len(g.Nodes)),
		Edges: make([]apiresp.EntityGraphEdge, len(g.Edges)), TotalEntities: len(g.Nodes), TotalEdges: len(g.Edges), Limit: int(g.Limit)}
	for i, n := range g.Nodes {
		color := "#90caf9"
		if n.MentionCount > 1 {
			color = "#42a5f5"
		}
		resp.Nodes[i] = apiresp.EntityGraphNode{Data: apiresp.EntityGraphNodeData{ID: n.ID, Label: n.Label,
			MentionCount: int(n.MentionCount), Color: &color}}
	}
	for i, e := range g.Edges {
		color, style := "#ffd700", "solid"
		resp.Edges[i] = apiresp.EntityGraphEdge{Data: apiresp.EntityGraphEdgeData{ID: e.Source + "-" + e.Target,
			Source: e.Source, Target: e.Target, LinkType: "cooccurrence", Weight: int(e.Count), Color: &color,
			LineStyle: &style, LastCooccurred: e.LastCooccurred}}
	}
	writeModel(w, resp)
}

func getEntity(es *entities.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	entityID, _ := b.Values["entity_id"].(string)
	where := "/v1/default/banks/" + bankID + "/entities/" + entityID
	f, err := entityFilter(b)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	e, err := es.Get(r.Context(), RequestContext(r), bankID, entityID, f)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	if e == nil {
		errmap.Write(w, errmap.New(http.StatusNotFound, "Entity "+entityID+" not found"))
		return
	}
	md, err := metadataObject(e.Metadata, "EntityDetailResponse")
	if err != nil {
		WriteError(w, err, where)
		return
	}
	writeModel(w, apiresp.EntityDetailResponse{ID: e.ID, CanonicalName: e.CanonicalName, MentionCount: int(e.MentionCount),
		FirstSeen: e.FirstSeen, LastSeen: e.LastSeen, Metadata: md, Observations: []apiresp.EntityObservationResponse{}})
}

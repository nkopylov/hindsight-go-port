package handlers

import (
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/observationtree"
)

func init() { registrars = append(registrars, (*Server).registerObservationTree) }

func (s *Server) registerObservationTree() error {
	if s.banks == nil {
		return nil
	}
	ot := observationtree.New(s.d.Engine, s.banks)
	return s.Handle(http.MethodGet, "/v1/default/banks/{bank_id}/observations/tree", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
		bankID, _ := b.Values["bank_id"].(string)
		where := "/v1/default/banks/" + bankID + "/observations/tree"
		f, err := entityFilter(b)
		if err != nil {
			WriteError(w, err, where)
			return
		}
		tree, err := ot.Tree(r.Context(), RequestContext(r), bankID, f)
		if err != nil {
			WriteError(w, err, where)
			return
		}
		writeModel(w, observationtree.Response(tree))
	})
}

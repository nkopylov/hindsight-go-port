package handlers

import (
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
)

const profileRetiredDetail = "The bank profile endpoints have been removed. Disposition traits and the reflect mission are bank " +
	"configuration: read them from GET /v1/default/banks/{bank_id}/config as `disposition_skepticism`, " +
	"`disposition_literalism`, `disposition_empathy` and `reflect_mission`, and write them with " +
	"PATCH /v1/default/banks/{bank_id}/config. The `name` field this endpoint also returned was a " +
	"display-only label; read it from GET /v1/default/banks."

const backgroundRetiredDetail = "The bank background endpoint has been removed. The background was folded into the reflect " +
	"mission: write it with PATCH /v1/default/banks/{bank_id}/config as `reflect_mission`. That " +
	"call replaces the value rather than merging into it, so read the current mission from " +
	"GET /v1/default/banks/{bank_id}/config first if you relied on this endpoint's append behaviour."

const regenerateRetiredDetail = "This endpoint is deprecated. Entity observations are no longer supported."

// registerGone registers the removed routes: they answer 410 after binding, without touching the
// engine (so without authentication).
func (s *Server) registerGone() error {
	fixed := func(detail string) func(http.ResponseWriter, *http.Request, *binding.Bound) {
		return func(w http.ResponseWriter, _ *http.Request, _ *binding.Bound) {
			errmap.Write(w, errmap.New(http.StatusGone, detail))
		}
	}
	routes := []struct {
		method, path string
		h            func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodPost, "/v1/default/banks/{bank_id}/entities/{entity_id}/regenerate", fixed(regenerateRetiredDetail)},
		{http.MethodGet, "/v1/default/banks/{bank_id}/profile", fixed(profileRetiredDetail)},
		{http.MethodPut, "/v1/default/banks/{bank_id}/profile", fixed(profileRetiredDetail)},
		{http.MethodPost, "/v1/default/banks/{bank_id}/background", fixed(backgroundRetiredDetail)},
		{http.MethodGet, "/v1/default/banks/{bank_id}/document-transfer", exportRemoved},
	}
	for _, r := range routes {
		if err := s.Handle(r.method, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

func exportRemoved(w http.ResponseWriter, _ *http.Request, b *binding.Bound) {
	bank, _ := b.Values["bank_id"].(string)
	errmap.Write(w, errmap.New(http.StatusGone, "Synchronous document export has been removed because it could take down the shared API on "+
		"large banks. Submit an async export via POST /v1/default/banks/"+bank+"/document-transfer/export, "+
		"poll GET /v1/default/banks/"+bank+"/operations/{operation_id}, then download the archive from "+
		"the download_url in the operation's result_metadata."))
}

package handlers

import (
	"context"
	"errors"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/banktemplate"
	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
)

func init() { registrars = append(registrars, (*Server).registerTemplates) }

// registerTemplates serves template import and export, and installs the default bank template on
// the engine so every bank this process creates gets it.
func (s *Server) registerTemplates() error {
	if s.banks == nil {
		return nil
	}
	embed := func(ctx context.Context, texts []string) ([][]float64, error) {
		emb, err := s.embeddings()
		if err != nil {
			return nil, err
		}
		return emb.Embed(ctx, texts, embeddings.Document)
	}
	svc := banktemplate.New(s.d.Engine, s.banks, mentalmodels.New(s.d.Engine, s.banks, embed), directives.New(s.d.Engine, s.banks))
	svc.Install()
	if err := s.Handle(http.MethodPost, "/v1/default/banks/{bank_id}/import", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
		importTemplate(svc, w, r, b)
	}); err != nil {
		return err
	}
	return s.Handle(http.MethodGet, "/v1/default/banks/{bank_id}/export", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
		bankID, _ := b.Values["bank_id"].(string)
		out, err := svc.Export(r.Context(), RequestContext(r), bankID)
		if err != nil {
			WriteError(w, err, "GET /v1/default/banks/"+bankID+"/export")
			return
		}
		writeRaw(w, out)
	})
}

func importTemplate(svc *banktemplate.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "POST /v1/default/banks/" + bankID + "/import"
	m, err := banktemplate.ParseBody(b.Body)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	if dry, _ := b.Values["dry_run"].(bool); dry {
		writeRaw(w, banktemplate.DryRun(bankID, m).JSON())
		return
	}
	res, err := svc.Apply(r.Context(), RequestContext(r), bankID, m)
	var conflict *banktemplate.PersistConflictError
	if errors.As(err, &conflict) {
		errmap.Write(w, errmap.New(http.StatusConflict, conflict.Error()))
		return
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	writeRaw(w, res.JSON())
}

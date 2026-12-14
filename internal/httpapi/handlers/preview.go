package handlers

import (
	"errors"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apireq"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/preview"
)

func init() { registrars = append(registrars, (*Server).registerPreview) }

func (s *Server) registerPreview() error {
	if s.banks == nil {
		return nil
	}
	preview.Register("reflect", preview.Reflect(s.d.Engine.Clock, s.banks, directives.New(s.d.Engine, s.banks)))
	pv := preview.New(s.d.Engine, s.banks)
	return s.Handle(http.MethodPost, "/v1/default/banks/{bank_id}/prompts/preview", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
		s.previewPrompt(pv, w, r, b)
	})
}

func (s *Server) previewPrompt(pv *preview.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	var req apireq.PromptPreviewRequest
	if err := b.DecodeModel("body", &req); err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	operation := "retain"
	if req.Operation != nil {
		operation = string(*req.Operation)
	}
	var strategy *string
	if v, err := req.Strategy.Get(); err == nil {
		strategy = &v
	}
	p, err := pv.Preview(r.Context(), RequestContext(r), bankID, operation, strategy)
	if errors.Is(err, preview.ErrNotRendered) {
		errmap.Write(w, errmap.New(http.StatusNotImplemented, "Not implemented yet"))
		return
	}
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/prompts/preview")
		return
	}
	writeModel(w, previewResponse(p))
}

func previewResponse(p *preview.Preview) apiresp.PromptPreviewResponse {
	resp := apiresp.PromptPreviewResponse{Messages: []apiresp.PromptMessageModel{}, Strategy: p.Strategy,
		Strategies: []string{}, RunSettings: []apiresp.RunSettingModel{}, SkippedReason: p.SkippedReason}
	for _, m := range p.Messages {
		mm := apiresp.PromptMessageModel{Role: m.Role, Blocks: []apiresp.PromptBlockModel{}}
		for _, bl := range m.Blocks {
			bm := apiresp.PromptBlockModel{Text: bl.Text, Source: bl.Source, Field: bl.Field, Section: bl.Section,
				Heading: bl.Heading, Active: bl.Active, Value: bl.Value, Kind: bl.Kind, Editable: bl.Editable}
			if bl.Choices != nil {
				bm.Choices = &bl.Choices
			}
			mm.Blocks = append(mm.Blocks, bm)
		}
		resp.Messages = append(resp.Messages, mm)
	}
	if p.Strategies != nil {
		resp.Strategies = p.Strategies
	}
	for _, rs := range p.RunSettings {
		resp.RunSettings = append(resp.RunSettings, apiresp.RunSettingModel{Field: rs.Field, Value: rs.Value, Kind: rs.Kind, Editable: rs.Editable})
	}
	if p.ResponseSchema != nil {
		o := object(p.ResponseSchema)
		resp.ResponseSchema = &o
	}
	return resp
}

package handlers

import (
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

func (s *Server) registerMonitoring() error {
	routes := []struct {
		path string
		h    func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{"/health", s.readiness},
		{"/health/ready", s.readiness},
		{"/health/live", s.liveness},
		{"/version", s.version},
		{"/v1/version", s.version},
		{"/metrics", s.metrics},
	}
	for _, r := range routes {
		if err := s.Handle(http.MethodGet, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) readiness(w http.ResponseWriter, r *http.Request, _ *binding.Bound) {
	h := s.d.Engine.HealthCheck(r.Context())
	status := http.StatusServiceUnavailable
	if v, _ := h.Get("status"); v == "healthy" {
		status = http.StatusOK
	}
	errmap.WriteJSON(w, status, h)
}

func (s *Server) liveness(w http.ResponseWriter, _ *http.Request, _ *binding.Bound) {
	up := clock.Since(s.d.Started).Seconds()
	if rounded, err := pyfmt.RoundDigits(up, 1); err == nil {
		up = rounded
	}
	writeModel(w, apiresp.LivenessResponse{Status: "alive", Version: version.API, UptimeSeconds: apiresp.Float(up)})
}

func (s *Server) version(w http.ResponseWriter, _ *http.Request, _ *binding.Bound) {
	c := s.d.Config
	writeModel(w, apiresp.VersionResponse{
		APIVersion: version.API,
		Features: apiresp.FeaturesInfo{
			Observations:      c.Bank.EnableObservations,
			MCP:               c.Static.MCPEnabled,
			Worker:            c.Static.WorkerEnabled,
			BankConfigAPI:     c.Static.EnableBankConfigAPI,
			BankLLMHealth:     c.Static.EnableBankLLMHealth,
			FileUploadAPI:     c.Static.EnableFileUploadAPI,
			DocumentExportAPI: c.Static.EnableDocumentExportAPI,
			DocumentImportAPI: c.Static.EnableDocumentImportAPI,
			KnowledgeBanks:    c.Static.EnableKB,
			Sessions:          c.Static.EnableSessions,
			AuditLog:          c.Bank.AuditLogEnabled,
			LLMTrace:          c.Static.LLMTraceEnabled,
			StoreDocumentText: c.Bank.StoreDocumentText,
		},
	})
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request, _ *binding.Bound) {
	s.d.Metrics.ServeHTTP(w, r)
}

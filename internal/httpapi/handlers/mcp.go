package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/backend"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	mcpserver "github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/tools"
	"github.com/nkopylov/hindsight-go-port/internal/memories"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pages"
	"github.com/nkopylov/hindsight-go-port/internal/stats"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

const (
	mcpPrefix = "/mcp"
	// EnvServeMCP=false answers 501 on /mcp, so hsfront sends MCP to the Python server.
	EnvServeMCP = "HINDSIGHT_GO_SERVE_MCP"
	envMCPBank  = "HINDSIGHT_MCP_BANK_ID"
)

func lookupEnv(environ []string, key string) string {
	v := ""
	for _, kv := range environ {
		if k, val, ok := strings.Cut(kv, "="); ok && k == key {
			v = val
		}
	}
	return v
}

// WithMCP puts the MCP server in front of next when MCP is enabled (and there is a database).
func (s *Server) WithMCP(environ []string, next http.Handler) (http.Handler, error) {
	if !s.d.Config.Static.MCPEnabled {
		return next, nil
	}
	if v := lookupEnv(environ, EnvServeMCP); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("%s=%q is not a boolean", EnvServeMCP, v)
		}
		if !on {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == mcpPrefix || strings.HasPrefix(r.URL.Path, mcpPrefix+"/") {
					errmap.Write(w, errmap.New(http.StatusNotImplemented, "Not implemented yet"))
					return
				}
				next.ServeHTTP(w, r)
			}), nil
		}
	}
	if s.banks == nil {
		return next, nil
	}
	eng, err := s.mcpEngine()
	if err != nil {
		return nil, err
	}
	c := s.d.Config
	extra, run, err := s.pluginTools()
	if err != nil {
		return nil, err
	}
	return mcpserver.New(mcpserver.Options{
		Extra: extra, ExtraTools: run,
		Prefix: mcpPrefix, AuthToken: c.Static.MCPAuthToken, PassHeaders: c.Static.ExtensionPassthroughHeaders, DefaultBank: lookupEnv(environ, envMCPBank),
		Stateless: c.Static.MCPStateless, Version: version.API,
		Catalog:      catalog.Options{Instructions: c.Static.MCPInstructions, EnabledTools: c.Bank.MCPEnabledTools},
		Backend:      &mcpserver.EngineBackend{Engine: s.d.Engine, Banks: s.banks, Extra: extra, MCPAuthDisabled: mcpserver.MCPAuthDisabled(environ)},
		KnowledgeOff: !c.Static.EnableKB, SessionsOff: !c.Static.EnableSessions,
		Tools: (&tools.Tools{Engine: eng, Sessions: &tools.SessionTools{Reader: s.Sessions(), Enabled: c.Static.EnableSessions},
			Knowledge: s.knowledgeTools()}).Call,
		Audit: s.audit, Next: next,
	}), nil
}

func (s *Server) mcpEngine() (*backend.Engine, error) {
	e := s.d.Engine
	rf, err := s.reflectService()
	if err != nil {
		return nil, err
	}
	emb, err := s.embeddings()
	if err != nil {
		return nil, err
	}
	if s.RetainEntry() == nil {
		return nil, errors.New("mcp: the retain service is not built")
	}
	mm := mentalmodels.New(e, s.banks, func(ctx context.Context, texts []string) ([][]float64, error) {
		return emb.Embed(ctx, texts, embeddings.Document)
	})
	return &backend.Engine{
		E: e, Banks: s.banks, Stats: stats.New(e, s.banks), Memories: memories.New(e, s.banks), Curation: s.curation(),
		Documents: s.documents(), Operations: s.ops, Directives: directives.New(e, s.banks),
		MentalModels: mm, Pages: pages.New(e, s.banks, mm, rf.EmbedQuery), Recaller: rf.Tools.Recaller, Reflector: rf,
		Retain: s.RetainEntry(),
	}, nil
}

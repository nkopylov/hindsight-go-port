package server

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// EngineBackend is the Backend over the engine and the bank service.
type EngineBackend struct {
	Engine *engine.Engine
	Banks  *banks.Service
	// MCPAuthDisabled is the API-key extension's mcp_auth_disabled: MCP requests skip the key check.
	MCPAuthDisabled bool
	// Extra are the tools of an MCP plugin.
	Extra []catalog.Tool
}

// MCPAuthDisabled reads HINDSIGHT_API_TENANT_MCP_AUTH_DISABLED for the API-key extension.
func MCPAuthDisabled(environ []string) bool {
	ext, flag := "", ""
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "HINDSIGHT_API_TENANT_EXTENSION":
			ext = v
		case "HINDSIGHT_API_TENANT_MCP_AUTH_DISABLED":
			flag = v
		}
	}
	switch strings.ToLower(flag) {
	case "true", "1", "yes":
		return ext == apikey.APIKeyExtension
	}
	return false
}

func (b *EngineBackend) AuthenticateMCP(ctx context.Context, rc *engine.RequestContext) (string, error) {
	if b.MCPAuthDisabled {
		return b.Engine.Config.Static.DatabaseSchema, nil
	}
	ctx, _, err := b.Engine.Scoped(ctx, rc, "", engine.NoBank)
	if err != nil {
		return "", err
	}
	return b.Engine.Names.Schema(ctx), nil
}

func (b *EngineBackend) ResolveAlias(ctx context.Context, rc *engine.RequestContext, bankID string) (string, error) {
	return b.Banks.ResolveAlias(ctx, rc, bankID)
}

func (b *EngineBackend) EnabledTools(ctx context.Context, rc *engine.RequestContext, bankID string) ([]string, error) {
	names, err := b.bankTools(ctx, bankID)
	if err != nil || b.Engine.Validator == nil {
		return names, err
	}
	offered := catalog.CanonicalSet(names)
	if names == nil {
		offered = catalog.All()
		for _, t := range b.Extra {
			offered[t.Name] = true
		}
	}
	var keep []string
	if err := b.Engine.Ask(ctx, "filter_mcp_tools", func(v plugin.OperationValidator) (err error) {
		keep, err = v.FilterMCPTools(ctx, engine.Actor(ctx, rc), bankID, slices.Sorted(maps.Keys(offered)))
		return err
	}); err != nil {
		slog.WarnContext(ctx, "The operation validator could not filter the MCP tools, so all stay", "error", err)
		return names, nil
	}
	keep = slices.DeleteFunc(slices.Clone(keep), func(name string) bool { return !offered[name] })
	if len(keep) == len(offered) {
		return names, nil
	}
	return append([]string{}, keep...), nil
}

// bankTools is the bank's resolved mcp_enabled_tools, nil for every tool.
func (b *EngineBackend) bankTools(ctx context.Context, bankID string) ([]string, error) {
	res, err := b.Engine.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	list, ok := res.Get("mcp_enabled_tools").([]any)
	if !ok {
		return nil, nil
	}
	names := make([]string, 0, len(list))
	for _, v := range list {
		if s, ok := v.(string); ok {
			names = append(names, s)
		}
	}
	return names, nil
}

func (b *EngineBackend) ServerInstructions(ctx context.Context, _ *engine.RequestContext, bankID string) (any, error) {
	res, err := b.Engine.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	return res.Get("mcp_server_instructions"), nil
}

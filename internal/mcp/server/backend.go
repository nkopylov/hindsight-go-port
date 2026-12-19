package server

import (
	"context"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
)

// EngineBackend is the Backend over the engine and the bank service.
type EngineBackend struct {
	Engine *engine.Engine
	Banks  *banks.Service
	// MCPAuthDisabled is the API-key extension's mcp_auth_disabled: MCP requests skip the key check.
	MCPAuthDisabled bool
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

func (b *EngineBackend) AuthenticateMCP(ctx context.Context, token *string) (string, error) {
	if b.MCPAuthDisabled {
		return b.Engine.Config.Static.DatabaseSchema, nil
	}
	ctx, err := b.Engine.Authenticate(ctx, &engine.RequestContext{APIKey: token})
	if err != nil {
		return "", err
	}
	return b.Engine.Names.Schema(ctx), nil
}

func (b *EngineBackend) ResolveAlias(ctx context.Context, rc *engine.RequestContext, bankID string) (string, error) {
	return b.Banks.ResolveAlias(ctx, rc, bankID)
}

func (b *EngineBackend) EnabledTools(ctx context.Context, _ *engine.RequestContext, bankID string) ([]string, error) {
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

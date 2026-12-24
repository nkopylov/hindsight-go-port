// Package apikey is tenant authentication: no authentication (the default), one API key from
// HINDSIGHT_API_TENANT_API_KEY, keys per user, Supabase tokens or keys with rights by tags, selected by HINDSIGHT_API_TENANT_EXTENSION.
package apikey

import (
	"context"
	"fmt"
	"strings"
)

// The two built-in tenant extensions the port supports.
const (
	APIKeyExtension  = "hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension"
	DefaultExtension = "hindsight_api.extensions.builtin.tenant:DefaultTenantExtension"
)

const (
	envExtension = "HINDSIGHT_API_TENANT_EXTENSION"
	envPrefix    = "HINDSIGHT_API_TENANT_"
)

// AuthenticationError is a refused caller; the API answers 401 "Authentication failed: <reason>".
type AuthenticationError struct{ Reason string }

func (e *AuthenticationError) Error() string { return "Authentication failed: " + e.Reason }

// LoadError is a tenant extension that cannot start; the server refuses to start.
type LoadError struct{ Msg string }

func (e *LoadError) Error() string { return e.Msg }

// Caller is who sent a request: the schema of their memories and, with keys per user, the user and
// a name for the key that does not give it away.
type Caller struct {
	Schema, TenantID, KeyID string
	// Rights limit the caller to some tags; nil is no limit.
	Rights *Rights
}

// Tenant is a schema whose background work this deployment does; ID is "" without users.
type Tenant struct{ Schema, ID string }

// Authenticator checks the request's API key (nil when the request sent none).
type Authenticator interface {
	Authenticate(ctx context.Context, apiKey *string) (Caller, error)
	Tenants() []Tenant
}

// PerUser reports whether a gives every user a schema of their own.
func PerUser(a Authenticator) bool {
	switch a.(type) {
	case *StaticKeys, *Supabase:
		return true
	}
	return false
}

type callerKey struct{}

// WithCaller returns ctx carrying the user and key an operation runs for.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom is the user and key of ctx, empty without users.
func CallerFrom(ctx context.Context) Caller {
	c, _ := ctx.Value(callerKey{}).(Caller)
	return c
}

// None accepts every caller.
type None struct{ Schema string }

func (n None) Authenticate(context.Context, *string) (Caller, error) {
	return Caller{Schema: n.Schema}, nil
}

func (n None) Tenants() []Tenant { return []Tenant{{Schema: n.Schema}} }

// Key accepts only the configured key, compared exactly.
type Key struct {
	Expected string
	Schema   string
}

func (k Key) Authenticate(_ context.Context, apiKey *string) (Caller, error) {
	if apiKey == nil || *apiKey != k.Expected {
		return Caller{}, &AuthenticationError{Reason: "Invalid API key"}
	}
	return Caller{Schema: k.Schema}, nil
}

func (k Key) Tenants() []Tenant { return []Tenant{{Schema: k.Schema}} }

// FromEnv builds the authenticator HINDSIGHT_API_TENANT_EXTENSION selects; schema is
// HINDSIGHT_API_DATABASE_SCHEMA.
func FromEnv(environ []string, schema string) (Authenticator, error) {
	ext := ""
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == envExtension {
			ext = v
		}
	}
	cfg := collectConfig(environ)
	switch ext {
	case "":
		return None{Schema: schema}, nil
	case DefaultExtension:
		if s, ok := cfg["schema"]; ok {
			schema = s
		}
		return None{Schema: schema}, nil
	case APIKeyExtension:
		if cfg["api_key"] == "" {
			return nil, &LoadError{Msg: "Failed to instantiate extension 'ApiKeyTenantExtension': " +
				"HINDSIGHT_API_TENANT_API_KEY is required when using ApiKeyTenantExtension"}
		}
		return Key{Expected: cfg["api_key"], Schema: schema}, nil
	case staticKeysExtension[0], staticKeysExtension[1]:
		s, err := newStaticKeys(cfg)
		if err != nil {
			return nil, &LoadError{Msg: "Failed to instantiate extension 'StaticKeysTenantExtension': " + err.Error()}
		}
		return s, nil
	case supabaseExtension[0], supabaseExtension[1]:
		s, err := newSupabase(cfg)
		if err != nil {
			return nil, &LoadError{Msg: "Failed to instantiate extension 'SupabaseTenantExtension': " + err.Error()}
		}
		return s, nil
	case KeyRightsExtension:
		k, err := newKeyRights(cfg, schema)
		if err != nil {
			return nil, &LoadError{Msg: err.Error()}
		}
		for _, kv := range environ {
			name, v, _ := strings.Cut(kv, "=")
			if (name == "HINDSIGHT_API_MCP_AUTH_TOKEN" || name == envPrefix+"MCP_AUTH_DISABLED") && v != "" {
				return nil, &LoadError{Msg: fmt.Sprintf("%s does not go with %s=%s: MCP clients would get past the rights of their keys. "+
					"Remove the variable; MCP clients send their key.", name, envExtension, KeyRightsExtension)}
			}
		}
		return k, nil
	}
	return nil, fmt.Errorf("unsupported configuration: %s=%s (only %s)", envExtension, ext, APIKeyExtension)
}

// collectConfig is the extension's config: every HINDSIGHT_API_TENANT_* variable but the
// extension itself, prefix stripped and lowercased, the later variable winning.
func collectConfig(environ []string) map[string]string {
	cfg := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(k, envPrefix) || k == envExtension {
			continue
		}
		cfg[strings.ToLower(k[len(envPrefix):])] = v
	}
	return cfg
}

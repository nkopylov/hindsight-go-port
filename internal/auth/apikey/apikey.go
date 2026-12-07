// Package apikey is tenant authentication: no authentication (the default) or one API key from
// HINDSIGHT_API_TENANT_API_KEY, selected by HINDSIGHT_API_TENANT_EXTENSION.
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

// Authenticator checks the request's API key (nil when the request sent none) and returns the
// tenant schema.
type Authenticator interface {
	Authenticate(ctx context.Context, apiKey *string) (string, error)
}

// None accepts every caller.
type None struct{ Schema string }

func (n None) Authenticate(context.Context, *string) (string, error) { return n.Schema, nil }

// Key accepts only the configured key, compared exactly.
type Key struct {
	Expected string
	Schema   string
}

func (k Key) Authenticate(_ context.Context, apiKey *string) (string, error) {
	if apiKey == nil || *apiKey != k.Expected {
		return "", &AuthenticationError{Reason: "Invalid API key"}
	}
	return k.Schema, nil
}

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

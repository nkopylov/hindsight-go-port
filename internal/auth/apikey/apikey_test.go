package apikey

import (
	"context"
	"errors"
	"testing"
)

func key(s string) *string { return &s }

func TestFromEnvNoExtension(t *testing.T) {
	a, err := FromEnv([]string{"HINDSIGHT_API_TENANT_API_KEY=ignored"}, "public")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []*string{nil, key(""), key("wrong")} {
		s, err := a.Authenticate(context.Background(), k)
		if err != nil || s != (Caller{Schema: "public"}) {
			t.Fatalf("no extension, key %v: caller %v err %v", k, s, err)
		}
	}
}

func TestFromEnvDefaultExtensionSchemaOverride(t *testing.T) {
	a, err := FromEnv([]string{"HINDSIGHT_API_TENANT_EXTENSION=" + DefaultExtension, "HINDSIGHT_API_TENANT_SCHEMA=tenant_x"}, "public")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := a.Authenticate(context.Background(), nil); err != nil || s != (Caller{Schema: "tenant_x"}) {
		t.Fatalf("caller %v err %v", s, err)
	}
	a, _ = FromEnv([]string{"HINDSIGHT_API_TENANT_EXTENSION=" + DefaultExtension}, "tenant_a")
	if s, _ := a.Authenticate(context.Background(), nil); s != (Caller{Schema: "tenant_a"}) {
		t.Fatalf("caller %v, want the configured one", s)
	}
}

func TestFromEnvAPIKeyRequired(t *testing.T) {
	for _, env := range [][]string{
		{"HINDSIGHT_API_TENANT_EXTENSION=" + APIKeyExtension},
		{"HINDSIGHT_API_TENANT_EXTENSION=" + APIKeyExtension, "HINDSIGHT_API_TENANT_API_KEY="},
	} {
		_, err := FromEnv(env, "public")
		want := "Failed to instantiate extension 'ApiKeyTenantExtension': HINDSIGHT_API_TENANT_API_KEY is required when using ApiKeyTenantExtension"
		if err == nil || err.Error() != want {
			t.Fatalf("env %v: err %v, want %q", env, err, want)
		}
	}
}

func TestAPIKey(t *testing.T) {
	a, err := FromEnv([]string{"HINDSIGHT_API_TENANT_EXTENSION=" + APIKeyExtension, "HINDSIGHT_API_TENANT_API_KEY= sk-1 "}, "tenant_a")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []*string{nil, key(""), key("sk-1"), key("SK-1 "), key(" sk-1")} {
		_, err := a.Authenticate(context.Background(), k)
		var ae *AuthenticationError
		if !errors.As(err, &ae) || ae.Reason != "Invalid API key" || err.Error() != "Authentication failed: Invalid API key" {
			t.Fatalf("key %v: err %v, want Invalid API key", k, err)
		}
	}
	s, err := a.Authenticate(context.Background(), key(" sk-1 "))
	if err != nil || s != (Caller{Schema: "tenant_a"}) {
		t.Fatalf("exact key: caller %v err %v", s, err)
	}
}

func TestCollectConfigLowercasesKeys(t *testing.T) {
	a, err := FromEnv([]string{"HINDSIGHT_API_TENANT_EXTENSION=" + APIKeyExtension, "HINDSIGHT_API_TENANT_Api_Key=k2"}, "public")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(context.Background(), key("k2")); err != nil {
		t.Fatal(err)
	}
}

func TestUnsupportedExtension(t *testing.T) {
	if _, err := FromEnv([]string{"HINDSIGHT_API_TENANT_EXTENSION=pkg.mod:Custom"}, "public"); err == nil {
		t.Fatal("custom tenant extension accepted")
	}
}

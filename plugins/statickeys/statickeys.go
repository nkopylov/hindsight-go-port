// Package statickeys is Hindsight's static-keys-tenant: an API key and a database schema per user. It is also the example
// of a sign-in plugin, since it uses nothing but package plugin.
//
//	HINDSIGHT_API_TENANT_EXTENSION=static-keys
//	HINDSIGHT_API_TENANT_USERS=alice:key1,bob:key2
package statickeys

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/plugin"
)

func init() {
	for _, name := range []string{"static-keys", "hindsight_ext_static_keys_tenant:StaticKeysTenantExtension",
		"hindsight_ext_static_keys_tenant.extension:StaticKeysTenantExtension"} {
		plugin.RegisterTenant(name, New)
	}
}

var (
	schemaPrefix = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\n?$`)
	userID       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
)

// maxSchemaLength is where Postgres cuts a name off: two longer ones could be the same schema.
const maxSchemaLength = 63

// Keys gives every user of HINDSIGHT_API_TENANT_USERS a schema of their own.
type Keys struct {
	users []plugin.TenantSchema
	keys  []staticKey
}

type staticKey struct {
	key    string
	caller plugin.Caller
}

// keyID names a key in logs without giving it away.
func keyID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:16]
}

// strip trims what Python counts as white space.
func strip(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f })
}

// New reads "user:key,user:key". No error repeats an entry or a key.
func New(cfg plugin.Settings) (plugin.Tenant, error) {
	const env = "HINDSIGHT_API_TENANT_USERS"
	prefix, ok := cfg["schema_prefix"]
	if !ok {
		prefix = "user"
	}
	if strip(cfg["users"]) == "" {
		return nil, errors.New(env + ` is required when using StaticKeysTenantExtension. Format: "user1:key1,user2:key2"`)
	}
	if !schemaPrefix.MatchString(prefix) {
		return nil, fmt.Errorf("Invalid schema_prefix '%s'. Must be a valid Postgres identifier "+ //nolint:staticcheck // Hindsight's text
			"(letters, digits, underscores, starting with a letter or underscore).", prefix)
	}
	s := &Keys{}
	for i, entry := range strings.Split(cfg["users"], ",") {
		entry = strip(entry)
		if entry == "" {
			continue
		}
		user, key, ok := strings.Cut(entry, ":")
		if !ok {
			return nil, fmt.Errorf(`Invalid %s entry at index %d. Expected format "user_id:api_key".`, env, i) //nolint:staticcheck,revive // Hindsight's text
		}
		user, key = strip(user), strip(key)
		if user == "" || key == "" {
			missing := "api_key"
			if user == "" {
				missing = "user_id"
			}
			return nil, fmt.Errorf("Invalid %s entry at index %d: %s must be non-empty.", env, i, missing) //nolint:staticcheck,revive // Hindsight's text
		}
		if !userID.MatchString(user) {
			return nil, fmt.Errorf("Invalid user_id '%s' in %s. Must start with a letter or underscore, then letters, digits, "+ //nolint:staticcheck // Hindsight's text
				"underscores or dashes.", user, env)
		}
		user = strings.ToLower(user)
		schema := prefix + "_" + strings.ReplaceAll(user, "-", "_")
		if len(schema) > maxSchemaLength {
			return nil, fmt.Errorf("Schema name '%s' for user_id '%s' exceeds the PostgreSQL identifier limit of %d characters.", //nolint:staticcheck,revive // Hindsight's text
				schema, user, maxSchemaLength)
		}
		if j := slices.IndexFunc(s.users, func(t plugin.TenantSchema) bool { return t.Schema == schema && t.ID != user }); j >= 0 {
			return nil, fmt.Errorf("Schema name '%s' for user_id '%s' is already claimed by user_id '%s'. "+ //nolint:staticcheck // Hindsight's text
				"Two distinct users cannot share one schema.", schema, user, s.users[j].ID)
		}
		if j := slices.IndexFunc(s.keys, func(k staticKey) bool { return k.key == key }); j >= 0 {
			return nil, fmt.Errorf("Duplicate API key (key_id '%s') in %s is configured for both user_id '%s' and user_id '%s'. "+ //nolint:staticcheck // Hindsight's text
				"Each key must be unique.", keyID(key), env, s.keys[j].caller.TenantID, user)
		}
		s.keys = append(s.keys, staticKey{key: key, caller: plugin.Caller{Schema: schema, TenantID: user, KeyID: keyID(key)}})
		if t := (plugin.TenantSchema{Schema: schema, ID: user}); !slices.Contains(s.users, t) {
			s.users = append(s.users, t)
		}
	}
	switch strings.ToLower(cfg["mcp_auth_disabled"]) {
	case "true", "1", "yes":
		return nil, errors.New("HINDSIGHT_API_TENANT_MCP_AUTH_DISABLED is not supported by StaticKeysTenantExtension: it would let " + //nolint:staticcheck // Hindsight's text
			"unauthenticated MCP clients into the base schema of a multi-user deployment. Remove the variable; MCP clients " +
			"authenticate with a user's API key.")
	}
	return s, nil
}

// Authenticate compares the key with every configured one in constant time.
func (s *Keys) Authenticate(_ context.Context, r plugin.Request) (plugin.Caller, error) {
	if r.APIKey == "" {
		return plugin.Caller{}, plugin.Refuse("Missing Authorization header. Expected: Bearer <api_key>")
	}
	for _, k := range s.keys {
		if subtle.ConstantTimeCompare([]byte(r.APIKey), []byte(k.key)) == 1 {
			return k.caller, nil
		}
	}
	return plugin.Caller{}, plugin.Refuse("Invalid API key")
}

// Tenants are the configured users.
func (s *Keys) Tenants(context.Context) ([]plugin.TenantSchema, error) {
	return slices.Clone(s.users), nil
}

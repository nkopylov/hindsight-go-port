package apikey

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

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// staticKeysExtension are the names of Hindsight's static-keys-tenant extension, which is built in here.
var staticKeysExtension = []string{"hindsight_ext_static_keys_tenant:StaticKeysTenantExtension",
	"hindsight_ext_static_keys_tenant.extension:StaticKeysTenantExtension"}

var (
	schemaPrefix = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\n?$`)
	userID       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
)

// maxSchemaLength is where Postgres cuts a name off: two longer ones could be the same schema.
const maxSchemaLength = 63

// StaticKeys gives every user of HINDSIGHT_API_TENANT_USERS a schema of their own.
type StaticKeys struct {
	users []Tenant
	keys  []staticKey
}

type staticKey struct {
	key    string
	caller Caller
}

// keyID names a key in logs without giving it away.
func keyID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:16]
}

// newStaticKeys reads "user:key,user:key". No error repeats an entry or a key.
func newStaticKeys(cfg map[string]string) (*StaticKeys, error) {
	const env = "HINDSIGHT_API_TENANT_USERS"
	prefix, ok := cfg["schema_prefix"]
	if !ok {
		prefix = "user"
	}
	if pyfmt.Strip(cfg["users"]) == "" {
		return nil, errors.New(env + ` is required when using StaticKeysTenantExtension. Format: "user1:key1,user2:key2"`)
	}
	if !schemaPrefix.MatchString(prefix) {
		return nil, fmt.Errorf("Invalid schema_prefix '%s'. Must be a valid Postgres identifier "+ //nolint:staticcheck // Hindsight's text
			"(letters, digits, underscores, starting with a letter or underscore).", prefix)
	}
	s := &StaticKeys{}
	for i, entry := range strings.Split(cfg["users"], ",") {
		entry = pyfmt.Strip(entry)
		if entry == "" {
			continue
		}
		user, key, ok := strings.Cut(entry, ":")
		if !ok {
			return nil, fmt.Errorf(`Invalid %s entry at index %d. Expected format "user_id:api_key".`, env, i) //nolint:staticcheck,revive // Hindsight's text
		}
		user, key = pyfmt.Strip(user), pyfmt.Strip(key)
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
		if j := slices.IndexFunc(s.users, func(t Tenant) bool { return t.Schema == schema && t.ID != user }); j >= 0 {
			return nil, fmt.Errorf("Schema name '%s' for user_id '%s' is already claimed by user_id '%s'. "+ //nolint:staticcheck // Hindsight's text
				"Two distinct users cannot share one schema.", schema, user, s.users[j].ID)
		}
		if j := slices.IndexFunc(s.keys, func(k staticKey) bool { return k.key == key }); j >= 0 {
			return nil, fmt.Errorf("Duplicate API key (key_id '%s') in %s is configured for both user_id '%s' and user_id '%s'. "+ //nolint:staticcheck // Hindsight's text
				"Each key must be unique.", keyID(key), env, s.keys[j].caller.TenantID, user)
		}
		s.keys = append(s.keys, staticKey{key: key, caller: Caller{Schema: schema, TenantID: user, KeyID: keyID(key)}})
		if t := (Tenant{Schema: schema, ID: user}); !slices.Contains(s.users, t) {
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
func (s *StaticKeys) Authenticate(_ context.Context, apiKey *string) (Caller, error) {
	if apiKey == nil || *apiKey == "" {
		return Caller{}, &AuthenticationError{Reason: "Missing Authorization header. Expected: Bearer <api_key>"}
	}
	for _, k := range s.keys {
		if subtle.ConstantTimeCompare([]byte(*apiKey), []byte(k.key)) == 1 {
			return k.caller, nil
		}
	}
	return Caller{}, &AuthenticationError{Reason: "Invalid API key"}
}

// Tenants are the configured users.
func (s *StaticKeys) Tenants() []Tenant { return slices.Clone(s.users) }

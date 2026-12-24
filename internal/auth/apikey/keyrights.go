package apikey

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// KeyRightsExtension selects keys with rights by tags. Hindsight has no such extension, so it does not start with this
// value, where it would ignore a variable of the port's own and let everybody in.
const KeyRightsExtension = "hindsight_go_port:KeyRights"

// Rights are what a limited key reaches in every bank.
type Rights struct {
	// Read are the tag groups an item's tags must satisfy.
	Read []tags.Group
	// Write are patterns: each tag of an item the key writes must match one.
	Write []string
}

// KeyRights accepts the keys of HINDSIGHT_API_TENANT_KEYS, all in one schema.
type KeyRights struct {
	schema string
	keys   []staticKey
}

func newKeyRights(cfg map[string]string, schema string) (*KeyRights, error) {
	const env = "HINDSIGHT_API_TENANT_KEYS"
	const format = env + ` must be a JSON list such as [{"key": "admin-key"}, {"key": "dan-key", "read": ["user:dan"], "write": ["user:dan"]}]`
	var entries []struct {
		Key   string    `json:"key"`
		Read  *[]string `json:"read"`
		Write *[]string `json:"write"`
	}
	d := json.NewDecoder(bytes.NewReader([]byte(cfg["keys"])))
	d.DisallowUnknownFields()
	if err := d.Decode(&entries); err != nil || len(entries) == 0 {
		return nil, errors.New(format)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New(format)
	}
	k := &KeyRights{schema: schema}
	for i, e := range entries {
		if e.Key == "" {
			return nil, fmt.Errorf("%s: entry %d has no key", env, i)
		}
		if slices.ContainsFunc(k.keys, func(o staticKey) bool { return o.key == e.Key }) {
			return nil, fmt.Errorf("%s: entry %d repeats a key", env, i)
		}
		c := Caller{Schema: schema, KeyID: keyID(e.Key)}
		if (e.Read == nil) != (e.Write == nil) {
			return nil, fmt.Errorf("%s: entry %d needs both read and write, or neither for a key without limits", env, i)
		}
		if e.Read != nil {
			if len(*e.Read) == 0 || slices.Contains(*e.Read, "") || slices.Contains(*e.Write, "") {
				return nil, fmt.Errorf("%s: entry %d needs at least one tag to read, and no tag may be empty", env, i)
			}
			c.Rights = &Rights{Write: *e.Write,
				Read: []tags.Group{{Kind: tags.Leaf, Tags: *e.Read, Match: tags.AnyStrict, Resolve: tags.ResolveExact}}}
		}
		k.keys = append(k.keys, staticKey{key: e.Key, caller: c})
	}
	return k, nil
}

// Authenticate compares the key with every configured one in constant time.
func (k *KeyRights) Authenticate(_ context.Context, apiKey *string) (Caller, error) {
	if apiKey != nil {
		for _, s := range k.keys {
			if subtle.ConstantTimeCompare([]byte(*apiKey), []byte(s.key)) == 1 {
				return s.caller, nil
			}
		}
	}
	return Caller{}, &AuthenticationError{Reason: "Invalid API key"}
}

func (k *KeyRights) Tenants() []Tenant { return []Tenant{{Schema: k.schema}} }

type staticKey struct {
	key    string
	caller Caller
}

// keyID names a key in logs without giving it away.
func keyID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:16]
}
